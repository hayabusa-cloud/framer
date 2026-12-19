// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

package framer_test

import (
	"fmt"

	"code.hybscloud.com/framer"
	"code.hybscloud.com/iox"
)

// The transport reports a pause as soon as it runs out of input.
type inputBuffer []byte

func (in *inputBuffer) Read(p []byte) (int, error) {
	n := copy(p, *in)
	*in = (*in)[n:]
	if len(*in) == 0 {
		return n, iox.ErrWouldBlock
	}
	return n, nil
}

// The final payload bytes can arrive before the read completes.
func ExampleReader_Read() {
	var in inputBuffer
	r := framer.NewReader(&in)
	buf := make([]byte, 8)
	received := 0

	// Each arrival resumes Read with the same full buffer.
	for _, data := range []string{"\x04pi", "ng", "\x02ok"} {
		in = append(in, data...)
		n, err := r.Read(buf)
		received += n
		switch err {
		case framer.ErrWouldBlock:
			fmt.Printf("paused after %d bytes\n", received)
		case nil:
			fmt.Printf("%d new bytes, complete message %q\n", n, buf[:received])
			fmt.Printf("unread frame %q\n", in)
			return
		default:
			panic(err)
		}
	}
	// Output:
	// paused after 2 bytes
	// paused after 4 bytes
	// 0 new bytes, complete message "ping"
	// unread frame "\x02ok"
}

// The transport signals that it needs more space as soon as it fills up.
type outputBuffer struct {
	wire []byte
	room int
}

func (out *outputBuffer) Write(p []byte) (int, error) {
	n := min(len(p), out.room)
	out.wire = append(out.wire, p[:n]...)
	out.room -= n
	if out.room == 0 {
		return n, iox.ErrWouldBlock
	}
	return n, nil
}

// A stream writer remembers how much of the message it has sent.
func ExampleWriter_Write() {
	out := &outputBuffer{room: 3} // One header byte and two payload bytes.
	w := framer.NewWriter(out)
	msg := []byte("ping")

	n, err := w.Write(msg)
	if err == framer.ErrWouldBlock {
		fmt.Printf("paused after %d payload bytes, wire %q\n", n, out.wire)
		out.room = 8
		n, err = w.Write(msg) // The writer skips the header and "pi".
	}
	if err != nil {
		panic(err)
	}
	fmt.Printf("%d more payload bytes, wire %q\n", n, out.wire)
	// Output:
	// paused after 2 payload bytes, wire "\x04pi"
	// 2 more payload bytes, wire "\x04ping"
}

// A packet writer can accept a whole packet and signal a pause together.
func ExampleWriter_Write_packet() {
	out := &outputBuffer{room: 4}
	w := framer.NewWriter(out, framer.WithWriteUDP())
	packet := []byte("ping")

	n, err := w.Write(packet)
	if err == framer.ErrWouldBlock {
		if n > 0 && n == len(packet) {
			fmt.Printf("accepted %q before pause\n", out.wire)
			packet = []byte("ok")
		}
		// With zero progress the original packet would still be pending.
		out.wire = out.wire[:0]
		out.room = 8
		n, err = w.Write(packet)
	}
	if err != nil {
		panic(err)
	}
	fmt.Printf("sent %d bytes in %q\n", n, out.wire)
	// Output:
	// accepted "ping" before pause
	// sent 2 bytes in "ok"
}
