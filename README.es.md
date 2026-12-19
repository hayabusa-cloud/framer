# framer

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/framer.svg)](https://pkg.go.dev/code.hybscloud.com/framer)
[![Benchmarks](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml/badge.svg)](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/framer/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/framer)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Mensajes sobre flujos de bytes y transportes por paquetes en Go.

[English](README.md) | [简体中文](README.zh-CN.md) | **Español** | [日本語](README.ja.md) | [Français](README.fr.md)

## Descripción general

`framer` es un paquete de Go que conserva los límites de los mensajes al leer y escribir con `io.Reader` e `io.Writer`.

Si envías `"ping"` y luego `"ok"` por TCP, el receptor podría leer primero `"pi"` y después `"ngok"`. TCP conserva el orden de los bytes, pero solo la aplicación sabe dónde termina cada mensaje.

En un flujo, `framer` antepone a cada mensaje la longitud de sus datos. El prefijo y los datos forman una *trama*. Así, el lector puede detenerse al terminar `"ping"` y dejar `"ok"` para la siguiente lectura. Si la operación se interrumpe a mitad de la trama, el lector o el escritor recuerda por dónde continuar.

Cuando el transporte ya entrega un paquete a la vez, `framer` conserva sus límites sin añadir ningún prefijo.

Usa [`NewReader` y `NewWriter`](#mensajes-en-un-flujo) para recibir y enviar mensajes completos. Si tu aplicación ya tiene los bytes de entrada, [`Decoder`](#decodificación-sobre-el-búfer-de-entrada) te permite procesar el mensaje por partes. Con [`Forwarder`](#reenvío-de-mensajes) puedes reenviar mensajes entre transportes que usan formatos de trama distintos.

## Instalación

Se requiere Go 1.27 o posterior.

```sh
go get code.hybscloud.com/framer
```

Ejecuta `go test -timeout=120s -run '^Example' -v .` en la raíz del módulo para probar los ejemplos de [reintentos](example_test.go) y del [códec](codec_example_test.go).

## Mensajes en un flujo

El modo predeterminado, `BinaryStream`, funciona con TCP, TLS sobre TCP, sockets Unix de flujo y tuberías. Con un `bytes.Buffer` puedes observar en memoria los mismos bytes que se transmitirían por la red.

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

El búfer contiene ahora `"\x04ping\x02ok"`. Cada longitud cuenta únicamente los bytes de datos. Lee los dos mensajes con un búfer en el que quepa cualquiera de ellos.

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

El código imprime `4 "ping"` y `2 "ok"`. Aunque haya espacio para 64 bytes, cada lectura que termina con éxito se detiene al final de un mensaje. Un mensaje vacío se codifica con un único byte de valor cero y su lectura devuelve `(0, nil)`.

### Lectura con un búfer pequeño

Al leer de un flujo, el lector comprueba dos límites. El límite de lectura fija el tamaño máximo de los mensajes que aceptas. La longitud del segmento que pasas a `Read` determina cuántos bytes caben en esa llamada.

Aquí el búfer tiene capacidad para ocho bytes, pero en la primera llamada solo se ofrecen dos.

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

La primera llamada lee la cabecera y devuelve `(0, io.ErrShortBuffer)`. Los datos del mensaje siguen en `src` y el lector recuerda la longitud. Al ampliar el segmento y volver a leer con el mismo lector, el programa imprime `4 "ping"` y deja intacta la trama siguiente.

Con `WithReadLimit(3)`, la primera llamada devolvería `ErrTooLong`. Ampliar el búfer no cambia ese límite.

### Lectura y escritura independientes

Si necesitas escribir mientras una lectura está en pausa, crea el lector y el escritor por separado con `NewReader(conn)` y `NewWriter(conn)`. Cada uno conserva su propia posición.

El [ejemplo con una tubería](examples/pipe_test.go) conecta un lector y un escritor mediante `net.Pipe`. Para alternar solicitudes y respuestas, el [ejemplo de eco](examples/tcp_test.go) usa `NewReadWriter`. Los dos sentidos comparten el estado de la trama, así que termina cada operación antes de cambiar de sentido. Los dos extremos síncronos de `NewPipe` también comparten estado. Accede a cada instancia de forma secuencial.

## Reanudar una operación en un flujo

Una operación no bloqueante puede requerir varias llamadas. Primero suma `n` y luego comprueba `err`. `framer.ErrWouldBlock` y `framer.ErrMore` son las mismas señales que ofrece [`iox`](https://pkg.go.dev/code.hybscloud.com/iox).

| Resultado | Siguiente paso |
|---|---|
| `nil` | Da por terminado el mensaje actual, aunque la llamada no haya transferido ningún byte. |
| `ErrWouldBlock` | Conserva la operación y reanúdala cuando el transporte esté listo. |
| `ErrMore` | Continúa la misma operación según los datos disponibles y el tiempo asignado al turno. Es posible que aún falten datos por llegar. |

### Cómo completar una lectura

Conserva `r`, el búfer completo `buf` y el contador acumulado `received` junto con la conexión. En cada turno, el bucle de eventos hace un intento y atiende la señal que devuelve este código.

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

En el [ejemplo de lectura](example_test.go), las dos primeras llamadas copian dos bytes cada una y devuelven `ErrWouldBlock`. La tercera devuelve `(0, nil)`. El mensaje completo está en `buf[:4]` y contiene `"ping"`. Termina de usar esos bytes antes de reutilizar el búfer.

### Una escritura en cuatro llamadas

Al reintentar una escritura en un flujo, pasa el **mensaje completo** al mismo escritor. Supongamos que `msg` contiene `"ping"` y que el transporte devuelve `ErrWouldBlock` cada vez que se llena su búfer de salida. Veamos qué envía cada llamada a `w.Write(msg)`.

| Llamada | Nuevos bytes transmitidos | Resultado | Bytes de datos acumulados |
|---|---|---|---|
| 1 | `\x04` | `(0, ErrWouldBlock)` | 0 |
| 2 | `"pi"` | `(2, ErrWouldBlock)` | 2 |
| 3 | `"ng"` | `(2, ErrWouldBlock)` | 4 |
| 4 | Ninguno | `(0, nil)` | 4 |

La primera llamada solo envía la cabecera. El escritor recuerda ese avance incluso en una trama vacía. En este ejemplo, la cuarta llamada completa el mensaje sin escribir ningún otro byte.

Conserva el mensaje sin cambios hasta recibir `nil`. El escritor guarda la longitud y la posición, de modo que no puede detectar si sustituyes el mensaje por otro del mismo tamaño. [Compara los reintentos en flujos y paquetes](agents/retry.md).

## Transportes por paquetes

Usa `Datagram` para UDP o datagramas Unix y `SeqPacket` para un adaptador de SCTP o WebSocket que trabaje por mensajes. La interfaz subyacente debe conservar un paquete por operación. Ambos modos transmiten los datos sin modificarlos.

- Si la lectura devuelve `(0, nil)`, se ha recibido un paquete vacío. Cero bytes con un error indican que no se recibió ningún paquete. Reserva espacio para el paquete entero porque el transporte podría descartar el exceso.
- Si la escritura devuelve `ErrWouldBlock` o `ErrMore` con cero bytes escritos, vuelve a enviar el paquete entero, aunque esté vacío. La escritura de un paquete vacío solo termina con `nil`.
- Con cualquiera de las dos señales, `n == len(p) && n > 0` indica que se aceptó el paquete completo. Envía el siguiente cuando el transporte esté listo. Una escritura parcial devuelve `io.ErrShortWrite`. Enviar el resto crearía un segundo paquete.

Con `WithReadLimit(4)`, un búfer de cuatro bytes puede ocultar que se descartó un quinto byte. Si el transporte indica cuántos bytes copió, pasa un búfer de cinco bytes a `Read`. Si devuelve `(5, ErrTooLong)`, descarta ese paquete. La siguiente lectura empieza con otro paquete.

## Decodificación sobre el búfer de entrada

Si ya tienes los bytes del flujo, usa `Decoder`. Cada llamada devuelve a lo sumo un `Chunk` y se detiene al final del mensaje actual. El recuento `n` incluye la cabecera y los datos. Avanza `n` bytes aunque el fragmento contenga menos datos. El bucle imprime el recuento, los datos, `Begin` y `End` de cada llamada.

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

La primera llamada consume el prefijo de longitud y `"pi"`. La segunda solo consume `"ng"` y deja la siguiente trama en el mismo segmento de memoria. `Chunk.Length` indica la longitud total de los datos del mensaje. `Begin` señala que la cabecera ya está validada y `End` junto con `nil` indica el final del mensaje. Un mensaje vacío activa ambos indicadores.

- `Chunk.Data` es una vista de solo lectura de la entrada con capacidad igual a su longitud. Mantén los bytes originales intactos mientras uses la vista. El decodificador no conserva la entrada. Copia los datos que necesites después de reutilizar el búfer.
- `ErrMore` indica que el decodificador ha consumido parte de una trama aún incompleta. Una cabecera parcial puede no producir ningún fragmento. Si se le pasa una entrada vacía a un decodificador activo, devuelve `ErrWouldBlock`. Continúa cuando lleguen más bytes.
- Cuando termine la entrada y hayas consumido todos los bytes, llama a `Finish`. Si queda una trama incompleta, devuelve `io.ErrUnexpectedEOF`. Tras un final normal, `Decode` devuelve `io.EOF`. Los errores persisten hasta llamar a `Reset`, que conserva la configuración. Reinicia la decodificación solo en un flujo nuevo o en un límite de trama conocido.

En el ejemplo, si el flujo termina después de `"pi"`, el decodificador ya ha entregado esos dos bytes. Al llamar a `Finish` obtendrás `io.ErrUnexpectedEOF`. Si un cambio requiere el mensaje completo, espera a `End` para aplicarlo.

## Formato de transmisión

`BinaryStream` usa la cabecera más corta posible para `L` bytes de datos. Las longitudes extendidas se codifican en orden big endian por defecto. Ambos extremos deben acordar el orden de los bytes.

| Bytes de datos | Cabecera | Tamaño |
|---|---|---|
| 0 ≤ L ≤ 253 | `L` | 1 byte |
| 254 ≤ L ≤ 65535 | `0xFE` seguido de `L` como entero de 16 bits sin signo | 3 bytes |
| 65536 ≤ L < 2⁵⁶ | `0xFF` seguido de `L` como entero de 56 bits sin signo | 8 bytes |

Para enviar la cabecera y los datos desde búferes separados, usa `EncodeHeader` para escribir solo el prefijo. Con 300 bytes de datos, el código imprime `fe012c`.

```go
payload := make([]byte, 300)
var header [framer.MaxHeaderSize]byte
n, err := framer.EncodeHeader(header[:], uint64(len(payload)), nil)
if err != nil {
	panic(err)
}
fmt.Printf("%x\n", header[:n])
```

Envía `header[:n]` y luego `payload`. Conserva ambos búferes hasta que las operaciones de E/S dejen de usarlos. Si se produce un error, el búfer de la cabecera queda intacto. `Decode` y `EncodeHeader` no realizan E/S, no reservan memoria en el heap ni copian los datos del mensaje.

Para comprobar que ambos extremos usan el mismo orden de bytes, envía un mensaje de 300 bytes. La cabecera es `fe 01 2c` en big endian y `fe 2c 01` en little endian. En un mensaje corto como `"ping"`, la cabecera de un solo byte no permite detectar esa diferencia.

El valor cero de `Decoder` usa el orden big endian y el máximo del formato, 2⁵⁶−1 bytes. `NewDecoder(order, limit)` y `EncodeHeader` solo admiten `nil` (big endian), `binary.BigEndian`, `binary.LittleEndian` o `binary.NativeEndian`. Un límite de cero selecciona el máximo del formato.

### Una cabecera dividida entre dos llamadas

Pasa la trama con 300 bytes de datos a un `Decoder` inicializado con su valor cero, en varios fragmentos, y añade una trama vacía al final. El decodificador puede indicar la longitud antes de recibir los datos del mensaje.

| Entrada de `Decode` | Bytes consumidos | Evento | Resultado |
|---|---|---|---|
| `fe 01` | 2 | Ninguno | `ErrMore` |
| `2c` | 1 | `Begin`, `Length = 300` | `ErrMore` |
| 300 bytes de datos seguidos de `00` | 300 | `End` | `nil` |
| `00` restante | 1 | `Begin`, `End`, `Length = 0` | `nil` |

Con `NewDecoder(nil, 256)`, la segunda llamada consume `2c` y devuelve `ErrTooLong` sin emitir `Begin`. Los datos del mensaje rechazado siguen a la cabecera. Si reinicias ahí el decodificador, interpretará el primer byte de datos como una nueva cabecera.

## Reenvío de mensajes

Usa `NewForwarder(dst, src, ...)` para leer un mensaje completo y escribirlo con el formato del destino. Crea el reenviador una sola vez.

```go
src := strings.NewReader("\x04ping\x02ok")
var dst bytes.Buffer
fwd := framer.NewForwarder(&dst, src, framer.WithReadTCP(), framer.WithWriteTCP())
```

En cada intento, llama a `ForwardOnce` sobre el mismo reenviador.

```go
n, err := fwd.ForwardOnce()
fmt.Printf("%d %q\n", n, dst.Bytes())
return err
```

La primera llamada imprime `4 "\x04ping"` y devuelve `nil`. La segunda añade la trama de `"ok"`. La siguiente devuelve `io.EOF`. Si la llamada se detiene en la fase de lectura, `n` cuenta los bytes de datos leídos en esa llamada. Si llega a la fase de escritura, `n` cuenta los bytes escritos. Sumar las dos fases podría contar algunos bytes dos veces.

Los dos extremos pueden usar transportes distintos. Para reenviar el flujo a un socket UDP conectado, pásalo como `dst` y sustituye `WithWriteTCP()` por `WithWriteUDP()`. Obtendrás dos datagramas independientes con `"ping"` y `"ok"`. Pasa los extremos del transporte directamente para que el reenvío aplique el formato una sola vez.

## Transferencias

`NewReader` y `NewWriter` devuelven interfaces estándar de Go. Sus tipos concretos implementan [`io.WriterTo` e `io.ReaderFrom`](https://pkg.go.dev/code.hybscloud.com/framer) para transferir varios mensajes. Ambos métodos consideran que el EOF del origen indica éxito. Tras cualquiera de las dos señales de control, vuelve a llamar al mismo método con el mismo origen y destino.

| Método | Datos transferidos | Recuento por llamada |
|---|---|---|
| `Reader.WriteTo(dst)` | Con un `io.Writer` ordinario, concatena los datos y reanuda la escritura a partir del primer byte pendiente. Si el destino es `*framer.Writer` o `*framer.ReadWriter`, conserva los mensajes, incluidos los vacíos, y aplica las reglas de reintento del destino. | Bytes de datos escritos en `dst` |
| `Writer.ReadFrom(src)` | Convierte cada lectura no vacía del origen en un mensaje. El tamaño de cada lectura determina los límites, incluso si la salida es por paquetes. | Bytes del origen aceptados por el escritor. Si solo se vacía la salida pendiente, el recuento es cero. |

Si el origen entrega `"pi"` y `"ng"` en lecturas separadas, `Writer.ReadFrom` genera dos mensajes. Si esos bytes forman un solo mensaje, pasa `"ping"` completo a `Write` o usa `ForwardOnce` si el origen ya entrega tramas.

### Cómo conservar mensajes vacíos con `io.Copy`

Copia los mismos tres mensajes dos veces, primero a un búfer ordinario y luego a un escritor que genera tramas. El mensaje del medio está vacío.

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

Ambas llamadas cuentan seis bytes de datos. En la primera salida no queda rastro del mensaje vacío. En la segunda, `\x00` marca su posición entre las otras dos tramas. Pasa `dst` directamente. Si lo envuelves en otro tipo que oculta el tipo concreto `*framer.Writer`, `WriteTo` lo tratará como un destino de bytes ordinario.

### Reanudar una transferencia

Si un paquete llega con datos y un error, `WriteTo` y `ForwardOnce` reenvían el paquete aceptado antes de comunicar el error del origen, incluso si la salida se interrumpe. `ReadFrom` hace lo mismo con los fragmentos aceptados. Si el último paquete llega con `io.EOF`, `ForwardOnce` completa el envío correctamente y comunica EOF en la siguiente llamada.

`io.Copy` e `iox.CopyPolicy` dan prioridad a `WriteTo` del origen sobre `ReadFrom` del destino. El método elegido se encarga de conservar los datos pendientes. En el bucle genérico de copia de bytes, devolver una señal de control tras una escritura parcial puede provocar `iox.ErrNoSeeker` si el origen no permite retroceder. Para conservar los bytes pendientes, usa `iox.CopyPolicy` desde el principio y configura la política para que devuelva `iox.PolicyRetry` ante las señales de escritura.

## Límites y errores

`WithReadLimit(n)` limita el tamaño en bytes de los datos de cada mensaje si `n` es positivo. En un flujo se comprueba la longitud declarada antes de leer los datos. Con paquetes, la comprobación se hace después de recibirlos, por lo que `Read` puede devolver un `n` superior al límite junto con `ErrTooLong`.

`WriteTo` y `ForwardOnce` usan un búfer de 64 KiB por defecto o del tamaño que indique el límite configurado. Para leer paquetes reservan un byte adicional que permite detectar tamaños excesivos antes de escribir. `WriteTo` excluye los bytes rechazados de su recuento. `ForwardOnce` puede contarlos como bytes leídos.

| Resultado | Significado y acción |
|---|---|
| `io.EOF` / `io.ErrUnexpectedEOF` | El fin del flujo entre tramas es normal. Si llega en mitad de la cabecera o de los datos, la trama está truncada. |
| `io.ErrShortBuffer` | En un flujo, repite `Read` con el mismo lector y un búfer mayor. En `ForwardOnce`, el búfer de reenvío es insuficiente. Configura su tamaño antes de leer la cabecera. |
| `io.ErrShortWrite` | Comprueba si hubo una escritura parcial de un paquete, un cambio de longitud al reintentar la escritura en un flujo o un recuento de escritura inválido. |
| `io.ErrNoProgress` | Una lectura de flujo con un búfer no vacío o un origen genérico de `ReadFrom` devolvió `(0, nil)`. Comprueba el origen antes de reintentar. |
| `ErrTooLong` | Rechaza el mensaje. Supera el límite configurado, el máximo del formato o el límite predeterminado de `WriteTo` o del reenvío de paquetes. |
| `ErrInvalidArgument` | Comprueba el origen o destino, el orden de bytes del códec y el límite del decodificador. |

## Opciones

`WithProtocol` y `WithByteOrder` se aplican a ambos sentidos. Para configurar uno solo, usa `WithReadProtocol`, `WithWriteProtocol`, `WithReadByteOrder` o `WithWriteByteOrder`. Si varias opciones modifican el mismo campo, prevalece la última.

| Transporte | Opciones de lectura y escritura | Modo |
|---|---|---|
| TCP o flujo Unix | `WithReadTCP` / `WithWriteTCP`, `WithReadUnix` / `WithWriteUnix` | `BinaryStream`, big endian |
| Flujo local | `WithReadLocal` / `WithWriteLocal` | `BinaryStream`, orden de bytes nativo |
| UDP o socket Unix por paquetes | `WithReadUDP` / `WithWriteUDP`, `WithReadUnixPacket` / `WithWriteUnixPacket` | `Datagram` |
| WebSocket o SCTP | `WithReadWebSocket` / `WithWriteWebSocket`, `WithReadSCTP` / `WithWriteSCTP` | `SeqPacket` |

Con la política predeterminada, `WithNonblock()`, la operación devuelve `ErrWouldBlock` de inmediato. El transporte subyacente aún puede bloquearse. Si devuelve `ErrWouldBlock` sin transferir bytes, `WithBlock()` o `WithRetryDelay(0)` cede el turno y reintenta la operación. Un intervalo positivo introduce una espera antes del reintento y uno negativo devuelve el control de inmediato. Si se transfirió algún byte, se omite la espera, incluso si solo se transfirió la cabecera y el recuento de datos es cero.

`WriteTo`, `ReadFrom` y `ForwardOnce` reutilizan sus búferes. Una vez preparados, no reservan memoria en el heap por mensaje. La [guía de pruebas de rendimiento](BENCHMARKS.md) explica cómo medir los mensajes completados, el caudal de datos útiles y las asignaciones de memoria.

## Portabilidad

Para intercambiar mensajes entre equipos o guardarlos en archivos, elige un orden de bytes fijo. El formato big endian predeterminado funciona entre arquitecturas distintas. Usa `WithReadLocal()` y `WithWriteLocal()` solo si los dos extremos tienen el mismo orden de bytes nativo.

El [flujo de trabajo de CI](.github/workflows/ci.yml) ejecuta las pruebas en Linux, macOS y Windows y las compila de forma cruzada para otras arquitecturas de Linux.

## Licencia

MIT · [LICENSE](LICENSE)

©2025 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
