# framer

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/framer.svg)](https://pkg.go.dev/code.hybscloud.com/framer)
[![Benchmarks](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml/badge.svg)](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/framer/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/framer)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

为 Go 字节流和分组传输保留消息边界。

[English](README.md) | **简体中文** | [Español](README.es.md) | [日本語](README.ja.md) | [Français](README.fr.md)

## 概述

`framer` 是一个 Go 包，让应用程序通过 `io.Reader` 和 `io.Writer` 收发数据时能保留消息边界。

假设你通过 TCP 依次发送 `"ping"` 和 `"ok"`。接收方可能先读到 `"pi"`，再读到 `"ngok"`。TCP 保证字节顺序，只有应用程序知道每条消息在哪里结束。

在字节流上，`framer` 会在每条消息前写入有效载荷的长度。这个长度前缀和有效载荷组成一帧。这样，读取端读完 `"ping"` 就能停下来，把 `"ok"` 留给下一次读取。即使读写在帧中途暂停，读取器或写入器也会记住进度。

如果底层传输每次已经交付一个完整的分组，`framer` 会直接保留分组边界，无需添加前缀。

用 [`NewReader` 和 `NewWriter`](#在字节流上收发消息) 收发完整消息。如果应用已经拿到了输入字节，可以用 [`Decoder`](#借用输入缓冲区解码) 分段处理消息。要在成帧方式不同的传输协议之间转发消息，可以使用 [`Forwarder`](#消息转发)。

## 安装

需要 Go 1.27 或更高版本。

```sh
go get code.hybscloud.com/framer
```

在模块根目录运行 `go test -timeout=120s -run '^Example' -v .`，即可查看[重试](example_test.go)和[编解码](codec_example_test.go)示例。

## 在字节流上收发消息

默认的 `BinaryStream` 模式适用于 TCP、基于 TCP 的 TLS、Unix 流式套接字和管道。用 `bytes.Buffer` 就能在内存中查看实际传输的字节。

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

缓冲区里现在是 `"\x04ping\x02ok"`。每个长度前缀只计算有效载荷的字节数。准备一个足以容纳其中任意一条消息的缓冲区，依次读出两条消息。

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

输出依次是 `4 "ping"` 和 `2 "ok"`。即使缓冲区能容纳 64 字节，每次成功读取也会在一条消息的末尾停止。空消息在传输时只占一个值为零的字节，读取时返回 `(0, nil)`。

### 读取缓冲区太小时

在字节流上，读取器会检查两项限制。读取上限决定允许接收多大的消息，传给 `Read` 的切片长度决定本次能装下多少字节。

下面的缓冲区容量为 8 字节，第一次调用只传入长度为 2 的切片。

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

第一次调用读完帧头后返回 `(0, io.ErrShortBuffer)`，有效载荷仍留在 `src` 中。读取器已经记住了长度。扩展切片后，用同一个读取器再读一次，程序会输出 `4 "ping"`，下一帧仍然完整。

若设置 `WithReadLimit(3)`，第一次调用就会返回 `ErrTooLong`，扩大缓冲区也无法改变这个上限。

### 独立收发

如果读取暂停时仍需写入，请分别调用 `NewReader(conn)` 和 `NewWriter(conn)`，让两个方向各自记录进度。

[管道示例](examples/pipe_test.go)在 `net.Pipe` 两端分别使用独立的读取器和写入器。[回显示例](examples/tcp_test.go)交替收发请求和响应，使用 `NewReadWriter` 让两个方向共享帧状态。因此，切换方向前要先完成当前操作。`NewPipe` 的两个同步端点也共享状态。请串行访问每个实例。

## 恢复流式读写

一次非阻塞操作可能需要多次调用才能完成。先累计 `n`，再检查 `err`。`framer.ErrWouldBlock` 和 `framer.ErrMore` 与 [`iox`](https://pkg.go.dev/code.hybscloud.com/iox) 中的同名信号相同。

| 返回值 | 下一步 |
|---|---|
| `nil` | 当前消息已完成，即使本次没有新增字节。 |
| `ErrWouldBlock` | 保留当前操作，等底层传输就绪后再继续。 |
| `ErrMore` | 根据可用输入和本轮允许的工作量继续当前操作。后续输入可能尚未到达。 |

### 读完一条消息

为每个连接保存 `r`、完整的 `buf` 和累计字节数 `received`。事件循环每轮尝试读取一次，并处理下列代码返回的信号。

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

在[读取示例](example_test.go)中，前两次调用各复制两个字节，均返回 `ErrWouldBlock`。第三次返回 `(0, nil)`。此时完整的消息是 `buf[:4]`，即 `"ping"`。用完这些字节后才能复用缓冲区。

### 用四次调用写完一帧

重试流式写入时，每次都要把**完整消息**传给原来的写入器。假设 `msg` 的内容是 `"ping"`，底层传输每次填满输出缓冲区时都会返回 `ErrWouldBlock`。四次调用 `w.Write(msg)` 的结果如下。

| 调用次数 | 本次发送的字节 | 返回值 | 累计有效载荷字节数 |
|---|---|---|---|
| 1 | `\x04` | `(0, ErrWouldBlock)` | 0 |
| 2 | `"pi"` | `(2, ErrWouldBlock)` | 2 |
| 3 | `"ng"` | `(2, ErrWouldBlock)` | 4 |
| 4 | 无 | `(0, nil)` | 4 |

第一次调用只发送帧头。即使是空帧，写入器也会记住这一步的进度。上例中，第四次调用无需再写入任何字节就能完成这条消息。

在收到 `nil` 之前，保持消息内容不变。写入器记录的是长度和偏移量，无法识别内容不同但长度相同的消息。参见[字节流和分组的重试方式](agents/retry.md)。

## 分组传输

UDP 和 Unix 数据报使用 `Datagram`，按消息收发的 SCTP 或 WebSocket 适配器使用 `SeqPacket`。底层接口每次操作必须保留一个完整的分组。两种模式都原样传递有效载荷。

- 读取分组时，`(0, nil)` 表示收到一个空分组。返回零字节且伴有错误时，没有收到分组。缓冲区应能容纳整个分组，否则底层传输可能丢弃超出部分。
- 若写入零字节并返回 `ErrWouldBlock` 或 `ErrMore`，重试时要传入整个分组，空分组也一样。只有返回 `nil` 才表示空分组写入成功。
- 若返回上述任一信号且 `n == len(p) && n > 0`，则整个分组已被接受。就绪后即可发送下一个分组。只写入部分分组时会返回 `io.ErrShortWrite`，再发送剩余部分会产生一个新的分组。

例如，设置 `WithReadLimit(4)` 后，若接收缓冲区只有 4 字节，第 5 个字节可能被截掉而无法察觉。如果底层传输返回实际复制的字节数，请给 `Read` 传入 5 字节的缓冲区。收到 `(5, ErrTooLong)` 时丢弃该分组。下一次读取会接收新的分组。

## 借用输入缓冲区解码

如果已经拿到了流中的字节，可以直接使用 `Decoder`。每次调用最多返回一个 `Chunk`，并在当前消息的末尾停止。计数 `n` 包含帧头和有效载荷。即使返回的数据更短，也要将输入向前推进 `n` 字节。下面的循环依次打印每次调用的计数、有效载荷、`Begin` 和 `End`。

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

第一次调用消耗长度前缀和 `"pi"`。第二次只消耗 `"ng"`，同一切片里还留着下一帧。`Chunk.Length` 是完整的有效载荷长度。`Begin` 表示帧头已通过校验，`End` 和 `nil` 一起表示消息已结束。空消息同时设置两个标志。

- `Chunk.Data` 是输入的只读视图，容量等于长度。使用期间须保持底层字节不变。解码器不会保留输入。如果数据需要比输入缓冲区存活更久，请先复制。
- `ErrMore` 表示解码器已经消耗了一些字节，但当前帧还不完整。只读到部分帧头时可能没有数据块。在解码尚未结束时传入空切片会返回 `ErrWouldBlock`。等新数据到达后再继续。
- 输入结束且所有字节都已处理后，调用 `Finish`。若帧不完整，将返回 `io.ErrUnexpectedEOF`。正常结束后，`Decode` 返回 `io.EOF`。错误状态会一直保留到调用 `Reset`，原有配置不变。只能从新流或已知的帧边界重新开始。

在上面的例子中，如果字节流在 `"pi"` 之后就结束了，解码器已经返回了这两个字节，随后调用 `Finish` 会得到 `io.ErrUnexpectedEOF`。若必须收到完整消息才能更新状态，请等到 `End` 再提交更改。

## 帧格式

对于 `L` 字节的有效载荷，`BinaryStream` 使用尽可能短的帧头。扩展长度默认采用大端字节序。通信双方的字节序必须一致。

| 有效载荷字节数 | 帧头 | 帧头长度 |
|---|---|---|
| 0 ≤ L ≤ 253 | `L` | 1 字节 |
| 254 ≤ L ≤ 65535 | `0xFE` 后接 16 位无符号整数 `L` | 3 字节 |
| 65536 ≤ L < 2⁵⁶ | `0xFF` 后接 56 位无符号整数 `L` | 8 字节 |

如果要分开存放帧头和有效载荷，可以用 `EncodeHeader` 只写入前缀。有效载荷为 300 字节时，下面的代码会打印 `fe012c`。

```go
payload := make([]byte, 300)
var header [framer.MaxHeaderSize]byte
n, err := framer.EncodeHeader(header[:], uint64(len(payload)), nil)
if err != nil {
	panic(err)
}
fmt.Printf("%x\n", header[:n])
```

先发送 `header[:n]`，再发送 `payload`。在 I/O 不再使用这两个缓冲区之前，要保持它们有效。发生错误时，帧头缓冲区保持不变。`Decode` 和 `EncodeHeader` 均不执行 I/O、不分配堆内存，也不复制有效载荷。

可以发送一条 300 字节的消息来检查两端的字节序是否一致。大端帧头为 `fe 01 2c`，小端帧头为 `fe 2c 01`。`"ping"` 这样的短消息只有一个字节的帧头，即使两端的字节序不同也看不出来。

`Decoder` 的零值使用大端字节序，长度上限为协议允许的 2⁵⁶−1 字节。`NewDecoder(order, limit)` 和 `EncodeHeader` 只接受 `nil`（大端）、`binary.BigEndian`、`binary.LittleEndian` 或 `binary.NativeEndian`。解码器的长度限制为零时采用协议上限。

### 分段到达的帧头

把上面这个有效载荷为 300 字节的帧分段传给零值 `Decoder`，再紧跟一个空帧。有效载荷还没到达时，解码器就能报告消息长度。

| 传给 `Decode` 的输入 | 消耗的字节数 | 事件 | 返回值 |
|---|---|---|---|
| `fe 01` | 2 | 无 | `ErrMore` |
| `2c` | 1 | `Begin`, `Length = 300` | `ErrMore` |
| 300 字节有效载荷，后跟 `00` | 300 | `End` | `nil` |
| 剩下的 `00` | 1 | `Begin`, `End`, `Length = 0` | `nil` |

若使用 `NewDecoder(nil, 256)`，第二次调用消耗 `2c` 后就会返回 `ErrTooLong`，不会发出 `Begin`。被拒绝的有效载荷仍然紧跟在帧头之后。如果此时重置解码器并继续解码，它会把有效载荷的第一个字节当成新帧头。

## 消息转发

用 `NewForwarder(dst, src, ...)` 创建转发器，读入一条完整消息后按目标端的格式写出。转发器只需创建一次。

```go
src := strings.NewReader("\x04ping\x02ok")
var dst bytes.Buffer
fwd := framer.NewForwarder(&dst, src, framer.WithReadTCP(), framer.WithWriteTCP())
```

每次尝试都在同一个转发器上调用 `ForwardOnce`。

```go
n, err := fwd.ForwardOnce()
fmt.Printf("%d %q\n", n, dst.Bytes())
return err
```

第一次调用打印 `4 "\x04ping"` 并返回 `nil`。第二次追加 `"ok"` 对应的帧。下一次返回 `io.EOF`。若在读取阶段暂停，`n` 是本次读入的有效载荷字节数。进入写入阶段后，`n` 只计算写出的字节数。把两个阶段的计数相加会重复计算部分字节。

转发的两端可以使用不同的传输协议。若要把这个字节流转发到已连接的 UDP 套接字，请将套接字作为 `dst`，并把 `WithWriteTCP()` 换成 `WithWriteUDP()`。这样就会发出两个独立的数据报，内容分别为 `"ping"` 和 `"ok"`。直接传入底层端点，让转发器只做一次帧处理。

## 批量传输

`NewReader` 和 `NewWriter` 返回 Go 标准接口。底层具体类型实现了 [`io.WriterTo` 和 `io.ReaderFrom`](https://pkg.go.dev/code.hybscloud.com/framer)，支持批量传输。两种方法都将源端的 EOF 视为成功。遇到任一控制信号后，使用原来的源端和目标端继续调用同一方法。

| 方法 | 传输方式 | 本次调用的计数 |
|---|---|---|
| `Reader.WriteTo(dst)` | 向普通 `io.Writer` 连续写入各条消息的有效载荷，重试时从尚未写入的部分继续。目标为 `*framer.Writer` 或 `*framer.ReadWriter` 时保留消息边界和空消息，并按目标端的规则重试。 | 写入 `dst` 的有效载荷字节数 |
| `Writer.ReadFrom(src)` | 源端每次读到的非空数据块各自组成一条消息。即使输出是分组，边界也由每次读取的大小决定。 | 写入器从源端接收的字节数。只写出待发送数据时计数为零。 |

若源端分两次读出 `"pi"` 和 `"ng"`，`Writer.ReadFrom` 会生成两条消息。如果这些字节本应属于同一条消息，可以把 `"ping"` 整体传给 `Write`，或者在源端已有帧边界时用 `ForwardOnce` 转发。

### 用 `io.Copy` 保留空消息

把同样的三条消息复制两次，第一次写入普通缓冲区，第二次通过写入器按帧写入。中间那条消息为空。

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

两次调用都计入了 6 字节的有效载荷。第一次输出没有留下空消息的痕迹，第二次输出中的 `\x00` 则标明了它在另外两帧之间的位置。请直接传入 `dst`。如果再包一层，隐藏了 `*framer.Writer` 这一具体类型，`WriteTo` 就会把它当作普通的字节输出端。

### 恢复传输

若源端返回分组数据的同时还返回了错误，`WriteTo` 和 `ForwardOnce` 会先转发已接收的分组，再报告源端错误，即使输出中途暂停也一样。`ReadFrom` 对已接收的数据块采用相同规则。若最后一个分组伴随 `io.EOF`，`ForwardOnce` 成功转发后会在下一次调用时报告 EOF。

`io.Copy` 和 `iox.CopyPolicy` 优先使用源端的 `WriteTo`，其次使用目标端的 `ReadFrom`。所选方法负责保留待写数据。在通用字节复制循环中，如果部分写入后直接返回控制信号，而源端又无法回退，就可能收到 `iox.ErrNoSeeker`。若需保留未写入的部分，请从一开始就使用 `iox.CopyPolicy`，让策略在收到写入端的控制信号时返回 `iox.PolicyRetry`。

## 长度限制和错误

`WithReadLimit(n)` 在 `n` 为正数时设置有效载荷的字节数上限。流式读取在读入有效载荷前检查声明的长度。分组读取在接收后才检查，因此 `Read` 返回 `ErrTooLong` 时，`n` 可能已经超过上限。

`WriteTo` 和 `ForwardOnce` 用配置的上限作为有效载荷缓冲区大小，默认为 64 KiB。读取分组时会多预留一个字节，以便在输出前检测超长分组。`WriteTo` 的计数不包含被拒绝的字节。`ForwardOnce` 可能将它们计入已读取的字节数。

| 返回值 | 含义和处理方式 |
|---|---|
| `io.EOF` / `io.ErrUnexpectedEOF` | 在帧之间读到 EOF 表示流正常结束。在帧头或有效载荷中途读到 EOF 表示帧被截断。 |
| `io.ErrShortBuffer` | 流式 `Read` 可在同一读取器上换用更大的缓冲区重试。对 `ForwardOnce` 而言，这表示转发缓冲区不足，应在读取帧头前设好大小。 |
| `io.ErrShortWrite` | 检查是否只写入了部分分组、重试时改变了流式消息的长度，或底层返回了无效的写入计数。 |
| `io.ErrNoProgress` | 向非空切片读取流数据或从通用 `ReadFrom` 源端读取时返回了 `(0, nil)`。重试前请检查源端。 |
| `ErrTooLong` | 拒绝该消息。长度超过了配置的限制、协议上限、`WriteTo` 或分组转发的默认上限。 |
| `ErrInvalidArgument` | 检查传输端点、编解码器的字节序和解码器的长度上限。 |

## 选项

`WithProtocol` 和 `WithByteOrder` 同时设置读写两个方向。单独设置某个方向时，可用 `WithReadProtocol`、`WithWriteProtocol`、`WithReadByteOrder` 或 `WithWriteByteOrder`。同一字段以后设置的值为准。

| 传输方式 | 读写预设 | 模式 |
|---|---|---|
| TCP 或 Unix 字节流 | `WithReadTCP` / `WithWriteTCP`、`WithReadUnix` / `WithWriteUnix` | `BinaryStream`，大端 |
| 本地字节流 | `WithReadLocal` / `WithWriteLocal` | `BinaryStream`，本机字节序 |
| UDP 或 Unix 分组套接字 | `WithReadUDP` / `WithWriteUDP`、`WithReadUnixPacket` / `WithWriteUnixPacket` | `Datagram` |
| WebSocket 或 SCTP | `WithReadWebSocket` / `WithWriteWebSocket`、`WithReadSCTP` / `WithWriteSCTP` | `SeqPacket` |

采用默认策略 `WithNonblock()` 时，读写操作会立即返回 `ErrWouldBlock`，底层传输本身仍可能阻塞。若底层返回 `ErrWouldBlock` 且没有传输任何字节，`WithBlock()` 或 `WithRetryDelay(0)` 会让出执行权后重试。延时为正时先休眠再重试，为负时立即返回。只要底层传输了字节，就会跳过等待，即使只传输了帧头而有效载荷计数仍为零。

`WriteTo`、`ReadFrom` 和 `ForwardOnce` 会复用缓冲区，进入稳态后无需为每条消息分配堆内存。[基准测试指南](BENCHMARKS.md)介绍了如何测量完成的消息数、有效载荷吞吐量和内存分配。

## 可移植性

跨机器传输消息或将消息写入文件时，应约定固定的字节序。默认的大端格式可以跨架构使用。只有在两端的本机字节序一致时，才使用 `WithReadLocal()` 和 `WithWriteLocal()`。

[CI 工作流](.github/workflows/ci.yml)在 Linux、macOS 和 Windows 上运行测试，并为其他 Linux 架构交叉编译测试程序。

## 许可证

MIT · [LICENSE](LICENSE)

©2025 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
