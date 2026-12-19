# framer

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/framer.svg)](https://pkg.go.dev/code.hybscloud.com/framer)
[![Benchmarks](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml/badge.svg)](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/framer/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/framer)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Go のバイトストリームとパケット通信でメッセージの境界を保ちます。

[English](README.md) | [简体中文](README.zh-CN.md) | [Español](README.es.md) | **日本語** | [Français](README.fr.md)

## 概要

`framer` は、`io.Reader` と `io.Writer` を使ったデータの送受信でメッセージの境界を保つ Go パッケージです。

TCP で `"ping"`、`"ok"` の順に送信しても、受信側では最初に `"pi"`、次に `"ngok"` と読めることがあります。TCP はバイトの順序を保ちますが、どこでメッセージが区切られるかを知っているのはアプリケーションだけです。

そこで `framer` は、ストリームにメッセージを書き込む際に、先頭にデータ本体の長さを付けます。この長さを表すヘッダーとデータ本体（ペイロード）を合わせて *フレーム* と呼びます。読み手は `"ping"` の末尾で止まり、`"ok"` を次の読み取りに残せます。フレームの途中で入出力が中断しても、読み手や書き手は再開する位置を覚えています。

もともとパケット単位でデータを受け渡す通信方式では、`framer` はヘッダーを追加せずにパケットの境界をそのまま利用します。

メッセージを丸ごと送受信するには [`NewReader` と `NewWriter`](#ストリームでの送受信) を使います。受信したバイト列がすでに手元にある場合は、[`Decoder`](#入力バッファを直接参照するデコード) でメッセージを少しずつ処理できます。フレーム形式が異なる通信路の間でメッセージを中継するには [`Forwarder`](#メッセージの中継) を使います。

## インストール

Go 1.27 以降が必要です。

```sh
go get code.hybscloud.com/framer
```

モジュールのルートで `go test -timeout=120s -run '^Example' -v .` を実行すると、[再試行](example_test.go)と[コーデック](codec_example_test.go)の例を確認できます。

## ストリームでの送受信

既定の `BinaryStream` モードは、TCP、TCP 上の TLS、Unix ストリームソケット、パイプで使えます。`bytes.Buffer` を使うと、実際に送信されるバイト列をメモリ上で確認できます。

```go
var wire bytes.Buffer
w := framer.NewWriter(&wire)
for _, msg := range []string{"ping", "ok"} {
	if _, err := w.Write([]byte(msg)); err != nil {
		panic(err)
	}
}
fmt.Printf("%q\n", wire.Bytes())
```

バッファの内容は `"\x04ping\x02ok"` です。先頭の長さにはペイロードのバイト数だけが入ります。どちらのメッセージも収まるバッファを用意して、順に読み取ります。

```go
r := framer.NewReader(&wire)
buf := make([]byte, 64)
for range 2 {
	n, err := r.Read(buf)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%d %q\n", n, buf[:n])
}
```

出力は `4 "ping"`、`2 "ok"` の順になります。バッファに 64 バイト分の空きがあっても、読み取りはメッセージの末尾で止まります。空のメッセージは値がゼロの 1 バイトで表し、読み取ると `(0, nil)` が返ります。

### 読み取りバッファが小さい場合

ストリームから読み取るときは、メッセージの長さを 2 つの値と照合します。受け付けるメッセージの最大長は読み取り上限で決まります。今回の呼び出しで格納できるバイト数は、`Read` に渡すスライスの長さで決まります。

次の例では容量が 8 バイトのバッファを用意し、最初は長さ 2 のスライスを渡します。

```go
src := strings.NewReader("\x04ping\x02ok")
buf := make([]byte, 2, 8)
r := framer.NewReader(src, framer.WithReadLimit(cap(buf)))

n, err := r.Read(buf)
if err == io.ErrShortBuffer {
	buf = buf[:cap(buf)]
	n, err = r.Read(buf)
}
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, buf[:n])
```

最初の呼び出しはヘッダーを読み取って `(0, io.ErrShortBuffer)` を返します。ペイロードは `src` に残り、読み手は長さを覚えています。スライスを広げて同じ読み手で再試行すると、`4 "ping"` と表示され、次のフレームは丸ごと残ります。

`WithReadLimit(3)` を指定した場合は最初の呼び出しで `ErrTooLong` が返ります。バッファを広げても、この上限は変わりません。

### 読み書きを独立に進める

読み取りの中断中にも書き込みを進めるには、`NewReader(conn)` と `NewWriter(conn)` を別々に呼び出します。読み手と書き手がそれぞれの位置を保持します。

[パイプの例](examples/pipe_test.go)では `net.Pipe` の両端に読み手と書き手を別々に用意します。リクエストと応答を交互にやり取りする[エコーの例](examples/tcp_test.go)では `NewReadWriter` を使います。読み書きでフレームの状態を共有するため、現在の操作を完了してから方向を切り替えます。`NewPipe` が返す同期パイプの両端も状態を共有します。各インスタンスへのアクセスは直列化してください。

## ストリーム操作の再開

ノンブロッキング操作では、完了までに複数回の呼び出しが必要になることがあります。まず `n` を加算し、次に `err` を確認します。`framer.ErrWouldBlock` と `framer.ErrMore` は [`iox`](https://pkg.go.dev/code.hybscloud.com/iox) の同名のシグナルです。

| 戻り値 | 次の処理 |
|---|---|
| `nil` | 今回の転送がゼロバイトでも、現在のメッセージの処理は完了です。 |
| `ErrWouldBlock` | 操作の状態を保ち、入出力が可能になったら再開します。 |
| `ErrMore` | 入力の有無と今回の処理量の上限に応じて同じ操作を続けます。次の入力がまだ届いていない場合もあります。 |

### 1 件のメッセージを読み終えるまで

接続ごとに `r`、バッファ `buf` 全体、累積バイト数 `received` を保持します。イベントループでは、処理の順番が来るたびに一度だけ読み取りを試み、次のコードが返すシグナルに応じて処理します。

```go
n, err := r.Read(buf)
received += n
if err != nil {
	return err
}
process(buf[:received])
received = 0
return nil
```

[読み取りの例](example_test.go)では、最初の 2 回の呼び出しでそれぞれ 2 バイトをコピーし、どちらも `ErrWouldBlock` を返します。3 回目の戻り値は `(0, nil)` です。これで `buf[:4]` にメッセージ `"ping"` がそろいます。このデータを使い終えてからバッファを再利用してください。

### 4 回の呼び出しで 1 フレームを書き込む例

ストリームへの書き込みを再開するときは、毎回同じ書き手に**メッセージ全体**を渡します。`msg` の内容は `"ping"` で、出力バッファがいっぱいになるたびに下位の書き込みが `ErrWouldBlock` を返すとします。`w.Write(msg)` を 4 回呼び出すと、次のように送信が進みます。

| 呼び出し | 今回送信したバイト列 | 戻り値 | ペイロードの累計バイト数 |
|---|---|---|---|
| 1 | `\x04` | `(0, ErrWouldBlock)` | 0 |
| 2 | `"pi"` | `(2, ErrWouldBlock)` | 2 |
| 3 | `"ng"` | `(2, ErrWouldBlock)` | 4 |
| 4 | なし | `(0, nil)` | 4 |

最初の呼び出しではヘッダーだけを送信します。書き手は空のフレームでも、ヘッダーをどこまで送ったかを覚えています。この例では 4 回目の呼び出しで、追加の書き込みなしにメッセージの送信が完了します。

`nil` が返るまでメッセージの内容を変えないでください。書き手が記録するのは長さと位置なので、同じ長さの別のメッセージに差し替えても検出できません。[ストリームとパケットの再試行の違い](agents/retry.md)も参照してください。

## パケット通信

UDP や Unix データグラムには `Datagram` を、メッセージ単位で動作する SCTP や WebSocket のアダプターには `SeqPacket` を選びます。下位のインターフェースは 1 回の操作で 1 パケットの境界を保つ必要があります。どちらのモードもペイロードをそのまま渡します。

- 読み取り結果が `(0, nil)` なら、空のパケットを受信しています。ゼロバイトでエラーがあれば、パケットはありません。バッファからあふれた部分は破棄されることがあるため、パケット全体が収まる容量を確保してください。
- 書き込みがゼロバイトで `ErrWouldBlock` または `ErrMore` が返ったら、空のパケットも含めてパケット全体を再度渡します。空のパケットの書き込みが成功するのは `nil` が返ったときだけです。
- どちらのシグナルでも、`n == len(p) && n > 0` ならパケット全体が受け付けられています。書き込みが可能になったら次のパケットに進みます。一部しか書き込めなかった場合は `io.ErrShortWrite` が返ります。残りを送ると別のパケットになります。

たとえば `WithReadLimit(4)` を指定しても、受信バッファが 4 バイトしかないと、5 バイト目が切り捨てられたことに気付けない場合があります。下位の読み取りがコピーしたバイト数を返すなら、`Read` には 5 バイトのバッファを渡します。`(5, ErrTooLong)` が返ったら、そのパケットを破棄します。次の読み取りは別のパケットから始まります。

## 入力バッファを直接参照するデコード

ストリームのバイト列をすでに受け取っている場合は `Decoder` を使います。1 回の呼び出しで返される `Chunk` は最大 1 個で、次のメッセージには進みません。消費したバイト数 `n` にはヘッダーとペイロードの両方が含まれます。返されたデータが短くても、入力を `n` バイト進めます。次のループは消費したバイト数、ペイロード、`Begin`、`End` の順に表示します。

```go
var d framer.Decoder
for _, input := range [][]byte{{4, 'p', 'i'}, {'n', 'g', 2, 'o', 'k'}} {
	for len(input) > 0 {
		n, chunk, err := d.Decode(input)
		input = input[n:]
		fmt.Printf("%d %q %t %t\n", n, chunk.Data, chunk.Begin, chunk.End)
		if err != nil && err != framer.ErrMore {
			panic(err)
		}
	}
}
if err := d.Finish(); err != nil {
	panic(err)
}
```

```text
3 "pi" true false
2 "ng" false true
3 "ok" true true
```

最初の呼び出しでは長さを表すヘッダーと `"pi"` を消費します。次は `"ng"` だけを消費し、同じスライスに次のフレームを残します。`Chunk.Length` はペイロード全体の長さです。`Begin` はヘッダーの検証が済んだことを示し、`End` と `nil` はメッセージの完了を示します。空のメッセージでは両方のフラグが立ちます。

- `Chunk.Data` は入力を参照する読み取り専用のスライスで、容量は長さと同じです。参照中は元のバイト列を書き換えないでください。デコーダーは入力への参照を保持しません。バッファの再利用後も必要なデータは、あらかじめコピーしておきます。
- `ErrMore` はバイトを消費したものの、まだフレームが完了していないことを示します。ヘッダーの一部だけを読んだ場合はチャンクが得られないこともあります。動作中のデコーダーに空の入力を渡すと `ErrWouldBlock` が返ります。新しい入力が届いたら再開します。
- 入力が終了し、全バイトを処理したら `Finish` を呼びます。フレームが途中で切れていると `io.ErrUnexpectedEOF` が返ります。正常終了後の `Decode` は `io.EOF` を返します。エラー状態は `Reset` まで続き、リセット後も設定は保たれます。新しいストリームの先頭か、フレームの境界が分かっている位置から再開してください。

この例で `"pi"` の直後にストリームが終了すると、デコーダーはすでにその 2 バイトを返していますが、`Finish` は `io.ErrUnexpectedEOF` を返します。メッセージ全体が必要な処理では、`End` を受け取ってから変更を反映します。

## フレーム形式

`BinaryStream` は、ペイロードの長さ `L` バイトを表せる最短のヘッダーを使います。拡張長のバイト順は既定でビッグエンディアンです。送受信側でバイト順をそろえてください。

| ペイロードのバイト数 | ヘッダー | サイズ |
|---|---|---|
| 0 ≤ L ≤ 253 | `L` | 1 バイト |
| 254 ≤ L ≤ 65535 | `0xFE` に続けて `L` を符号なし 16 ビット整数で格納 | 3 バイト |
| 65536 ≤ L < 2⁵⁶ | `0xFF` に続けて `L` を符号なし 56 ビット整数で格納 | 8 バイト |

ヘッダーとペイロードを別々のバッファから送る場合は、`EncodeHeader` でヘッダーだけを書き込めます。ペイロードが 300 バイトなら `fe012c` と表示されます。

```go
payload := make([]byte, 300)
var header [framer.MaxHeaderSize]byte
n, err := framer.EncodeHeader(header[:], uint64(len(payload)), nil)
if err != nil {
	panic(err)
}
fmt.Printf("%x\n", header[:n])
```

`header[:n]`、`payload` の順に送信します。入出力処理が両方のバッファを使い終えるまで、それぞれの内容を保持してください。エラー時にはヘッダーの格納先は変更されません。`Decode` と `EncodeHeader` は入出力、ヒープ割り当て、ペイロードのコピーを行いません。

送受信側でバイト順が一致しているかどうかを確認するには、300 バイトのメッセージを送ってみます。ヘッダーはビッグエンディアンで `fe 01 2c`、リトルエンディアンで `fe 2c 01` です。`"ping"` のような短いメッセージではヘッダーが 1 バイトなので、バイト順の不一致を検出できません。

`Decoder` のゼロ値ではビッグエンディアンを使い、上限は形式上の最大値である 2⁵⁶−1 バイトです。`NewDecoder(order, limit)` と `EncodeHeader` が受け付けるバイト順は `nil`（ビッグエンディアン）、`binary.BigEndian`、`binary.LittleEndian`、`binary.NativeEndian` のみです。デコーダーの上限にゼロを指定すると形式上の最大値が使われます。

### ヘッダーが分割されて届く場合

上の 300 バイトのメッセージに空のフレームを続け、ゼロ値の `Decoder` に分けて渡します。ペイロードが届く前に、デコーダーはメッセージの長さを通知できます。

| `Decode` への入力 | 消費バイト数 | イベント | 戻り値 |
|---|---|---|---|
| `fe 01` | 2 | なし | `ErrMore` |
| `2c` | 1 | `Begin`, `Length = 300` | `ErrMore` |
| 300 バイトのペイロードと後続の `00` | 300 | `End` | `nil` |
| 残った `00` | 1 | `Begin`, `End`, `Length = 0` | `nil` |

`NewDecoder(nil, 256)` を使うと、2 回目の呼び出しで `2c` を消費し、`Begin` を通知せずに `ErrTooLong` を返します。ヘッダーの後には拒否したメッセージのペイロードが続きます。この位置でデコーダーをリセットして処理を続けると、ペイロードの先頭バイトが新しいヘッダーとして解釈されます。

## メッセージの中継

`NewForwarder(dst, src, ...)` で中継用のインスタンスを一度だけ作成します。メッセージを 1 件読み終えてから、宛先の形式で書き出します。

```go
src := strings.NewReader("\x04ping\x02ok")
var dst bytes.Buffer
fwd := framer.NewForwarder(&dst, src, framer.WithReadTCP(), framer.WithWriteTCP())
```

処理を進めるたびに、同じインスタンスの `ForwardOnce` を呼びます。

```go
n, err := fwd.ForwardOnce()
fmt.Printf("%d %q\n", n, dst.Bytes())
return err
```

最初の呼び出しは `4 "\x04ping"` と表示し、`nil` を返します。2 回目は `"ok"` のフレームを追記し、次の呼び出しで `io.EOF` が返ります。読み取り中に中断した場合、`n` は今回読み取ったペイロードのバイト数です。書き込みに進んだ場合、`n` は今回書き込んだバイト数です。両段階の値を足すと、同じバイトを二重に数えることがあります。

入出力で異なる通信方式を使うこともできます。このストリームを接続済みの UDP ソケットに中継するには、ソケットを `dst` に渡し、`WithWriteTCP()` を `WithWriteUDP()` に変更します。`"ping"` と `"ok"` がそれぞれ独立したデータグラムとして送信されます。フレーム処理が重複しないように、入出力には下位の通信路を直接渡します。

## 一括転送

`NewReader` と `NewWriter` は Go の標準インターフェースを返します。その具象型は一括転送用の [`io.WriterTo` と `io.ReaderFrom`](https://pkg.go.dev/code.hybscloud.com/framer) を実装しています。どちらも入力元の EOF を正常終了として扱います。いずれの制御シグナルを受け取った場合も、入力元と出力先を変えずに同じメソッドを再開します。

| メソッド | 転送内容 | 呼び出しごとのバイト数 |
|---|---|---|
| `Reader.WriteTo(dst)` | 通常の `io.Writer` にはペイロードを連結して書き込み、再開時には未送信の部分から続けます。出力先が `*framer.Writer` または `*framer.ReadWriter` なら、空のメッセージも含めて境界を保ち、出力先の規則に従って再試行します。 | `dst` に書き込んだペイロードのバイト数 |
| `Writer.ReadFrom(src)` | 入力元から一度に読み取った空でないデータを 1 メッセージにします。パケット出力でも、読み取りの単位で境界が決まります。 | 書き手が入力元から受け取ったバイト数。保留中のデータを書き出しただけならゼロです。 |

入力元から `"pi"` と `"ng"` が別々に読み取られると、`Writer.ReadFrom` は 2 件のメッセージを作ります。1 件として送りたい場合は `"ping"` 全体を `Write` に渡します。入力がすでにフレーム化されていれば `ForwardOnce` で中継できます。

### `io.Copy` で空のメッセージを保つ

同じ 3 件のメッセージを、まず通常のバッファに、次にフレームを書き出す書き手にコピーします。真ん中のメッセージは空です。

```go
const input = "\x04ping\x00\x02ok"
var plain, framed bytes.Buffer

n, err := io.Copy(&plain, framer.NewReader(strings.NewReader(input)))
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, plain.Bytes())

dst := framer.NewWriter(&framed)
n, err = io.Copy(dst, framer.NewReader(strings.NewReader(input)))
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, framed.Bytes())
```

```text
6 "pingok"
6 "\x04ping\x00\x02ok"
```

どちらの呼び出しもペイロードの合計は 6 バイトです。最初の出力では空のメッセージがあったことが分かりません。2 番目の出力では、2 つのフレームの間にある `\x00` がその位置を示します。`dst` はそのまま渡してください。ラッパーで具象型 `*framer.Writer` が隠れると、`WriteTo` は通常のバイト列の出力先として扱います。

### 転送の再開

パケットのデータとエラーを同時に受け取ると、`WriteTo` と `ForwardOnce` は、出力が途中で中断しても受け付けたパケットを転送してから入力元のエラーを返します。`ReadFrom` も読み取ったデータを同様に扱います。最後のパケットとともに `io.EOF` を受け取った場合、`ForwardOnce` はその転送を正常に完了し、次の呼び出しで EOF を返します。

`io.Copy` と `iox.CopyPolicy` は、出力先の `ReadFrom` よりも入力元の `WriteTo` を優先します。選ばれたメソッドが未送信のデータを保持します。汎用のバイトコピーループで一部を書き込んだ後に制御シグナルを返すと、入力元を巻き戻せない場合に `iox.ErrNoSeeker` が返ることがあります。残りを保持するには、最初から `iox.CopyPolicy` を使い、書き込み側のシグナルに対してポリシーが `iox.PolicyRetry` を返すようにします。

## 上限とエラー

`WithReadLimit(n)` は `n` が正の場合にペイロードのバイト数に上限を設定します。ストリームではペイロードを読む前にヘッダーの長さ情報を確認します。パケットでは受信後に確認するため、`Read` が `ErrTooLong` とともに上限を超える `n` を返すことがあります。

`WriteTo` と `ForwardOnce` は設定した上限と同じ大きさのペイロード用バッファを使います。既定では 64 KiB です。パケット入力では、出力前に上限超過を検出できるように 1 バイト余分に確保します。`WriteTo` の転送量には拒否したバイトを含めません。`ForwardOnce` は読み取ったバイト数に含めることがあります。

| 戻り値 | 意味と対処 |
|---|---|
| `io.EOF` / `io.ErrUnexpectedEOF` | フレーム間の EOF は正常終了です。ヘッダーやペイロードの途中の EOF は、フレームが途中で切れたことを示します。 |
| `io.ErrShortBuffer` | ストリームの `Read` では同じ読み手に大きなバッファを渡して再試行します。`ForwardOnce` では中継用バッファが不足しています。ヘッダーを読み始める前にサイズを決めてください。 |
| `io.ErrShortWrite` | パケットの一部しか書けなかったか、ストリームの再試行時にメッセージ長が変わったか、書き込みバイト数が不正でないかを確認します。 |
| `io.ErrNoProgress` | 空でないスライスへのストリーム読み取りか、`ReadFrom` の汎用入力元が `(0, nil)` を返しました。再試行前に入力元を確認します。 |
| `ErrTooLong` | メッセージを拒否します。設定した上限、形式上の最大値、または `WriteTo` やパケット中継の既定の上限を超えています。 |
| `ErrInvalidArgument` | 入出力先、コーデックのバイト順、デコーダーの上限を確認します。 |

## オプション

`WithProtocol` と `WithByteOrder` は読み書きの両方に適用されます。片方向だけ設定するには `WithReadProtocol`、`WithWriteProtocol`、`WithReadByteOrder`、`WithWriteByteOrder` を使います。同じ項目については後から指定した値が優先されます。

| 通信方式 | 読み書きの設定 | モード |
|---|---|---|
| TCP または Unix ストリーム | `WithReadTCP` / `WithWriteTCP`、`WithReadUnix` / `WithWriteUnix` | `BinaryStream`、ビッグエンディアン |
| ローカルストリーム | `WithReadLocal` / `WithWriteLocal` | `BinaryStream`、ネイティブバイト順 |
| UDP または Unix パケットソケット | `WithReadUDP` / `WithWriteUDP`、`WithReadUnixPacket` / `WithWriteUnixPacket` | `Datagram` |
| WebSocket または SCTP | `WithReadWebSocket` / `WithWriteWebSocket`、`WithReadSCTP` / `WithWriteSCTP` | `SeqPacket` |

既定の設定 `WithNonblock()` では、読み書きの操作が `ErrWouldBlock` をすぐに返します。下位の入出力自体はブロックすることがあります。転送がゼロバイトで `ErrWouldBlock` が返った場合、`WithBlock()` または `WithRetryDelay(0)` は実行権を譲ってから再試行します。待ち時間が正なら指定時間だけ待って再試行し、負ならすぐに制御を返します。下位の入出力で 1 バイトでも転送されれば、ヘッダーだけでペイロードがゼロバイトのときも待機しません。

`WriteTo`、`ReadFrom`、`ForwardOnce` はバッファを再利用し、準備が済めばメッセージごとにヒープ領域を割り当てることはありません。完了したメッセージ数、ペイロードのスループット、メモリ割り当ての測定方法は[ベンチマークガイド](BENCHMARKS.md)にまとめています。

## 移植性

マシン間でメッセージをやり取りしたり、ファイルに保存したりする場合は、バイト順を固定します。既定のビッグエンディアン形式は異なるアーキテクチャ間でも使えます。`WithReadLocal()` と `WithWriteLocal()` は、送受信側のネイティブバイト順が一致する場合に限って使います。

[CI ワークフロー](.github/workflows/ci.yml)では Linux、macOS、Windows でテストを実行し、ほかの Linux アーキテクチャ向けにはテストをクロスコンパイルします。

## ライセンス

MIT · [LICENSE](LICENSE)

©2025 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
