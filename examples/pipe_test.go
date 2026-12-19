//go:build examples
// +build examples

package examples_test

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"testing"

	"code.hybscloud.com/framer"
)

func TestExample_NetPipe_StreamFraming(t *testing.T) {
	t.Parallel()

	// The two endpoints share a byte stream. The length prefix marks each message.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	w := framer.NewWriter(c1, framer.WithWriteTCP())
	r := framer.NewReader(c2, framer.WithReadTCP())

	msgs := [][]byte{
		[]byte("hello"),
		nil, // A zero length still puts a header on the stream.
		[]byte("world"),
		bytes.Repeat([]byte("A"), 300), // A 300-byte payload needs a three-byte header.
	}

	writeDone := make(chan error, 1)
	go func() {
		defer c1.Close()
		for i, m := range msgs {
			n, err := w.Write(m)
			if err != nil {
				writeDone <- fmt.Errorf("write[%d]: %w", i, err)
				return
			}
			if n != len(m) {
				writeDone <- fmt.Errorf("write[%d]: n=%d want=%d", i, n, len(m))
				return
			}
		}
		writeDone <- nil
	}()

	// Reuse one buffer. A successful read stops at the next message boundary.
	buf := make([]byte, 512)
	for i, want := range msgs {
		n, err := r.Read(buf)
		if err != nil {
			t.Fatalf("read[%d]: %v", i, err)
		}
		if n != len(want) {
			t.Fatalf("read[%d]: n=%d want=%d", i, n, len(want))
		}
		if !bytes.Equal(buf[:n], want) {
			t.Fatalf("read[%d]: payload mismatch", i)
		}
	}

	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}

	// Only the closed stream yields EOF. The empty message returned (0, nil).
	if n, err := r.Read(buf); n != 0 || err != io.EOF {
		t.Fatalf("extra read: n=%d err=%v", n, err)
	}
}
