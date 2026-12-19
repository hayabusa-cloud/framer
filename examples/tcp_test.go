//go:build examples
// +build examples

package examples_test

import (
	"bytes"
	"fmt"
	"net"
	"testing"
	"time"

	"code.hybscloud.com/framer"
)

func TestExample_TCP_StreamFramingAndEcho(t *testing.T) {
	t.Parallel()

	// Use TCP framing over an in-memory stream so the example needs no listener.
	cClient, cServer := net.Pipe()
	defer cClient.Close()

	msgs := [][]byte{
		[]byte("hello over tcp"),
		bytes.Repeat([]byte("B"), 260), // The two-byte length follows 0xFE.
		[]byte("bye"),
	}

	// Read and write in turn because NewReadWriter shares framing state.
	done := make(chan error, 1)
	go func() {
		defer cServer.Close()
		rw := framer.NewReadWriter(cServer, cServer, framer.WithReadTCP(), framer.WithWriteTCP())
		buf := make([]byte, 4096)
		for i := range msgs {
			n, err := rw.Read(buf)
			if err != nil {
				done <- fmt.Errorf("server read[%d]: %w", i, err)
				return
			}
			// Echo only the current payload before reusing the buffer.
			if _, err := rw.Write(buf[:n]); err != nil {
				done <- fmt.Errorf("server write[%d]: %w", i, err)
				return
			}
		}
		done <- nil
	}()

	// net.Pipe is synchronous. Read each echo before sending another request.
	rw := framer.NewReadWriter(cClient, cClient, framer.WithReadTCP(), framer.WithWriteTCP())
	buf := make([]byte, 4096)
	for i, m := range msgs {
		n, err := rw.Write(m)
		if err != nil {
			t.Fatalf("client write[%d]: %v", i, err)
		}
		if n != len(m) {
			t.Fatalf("client write[%d]: n=%d want=%d", i, n, len(m))
		}
		n, err = rw.Read(buf)
		if err != nil {
			t.Fatalf("client read[%d]: %v", i, err)
		}
		if !bytes.Equal(buf[:n], m) {
			t.Fatalf("echo mismatch[%d]: got=%q want=%q", i, buf[:n], m)
		}
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for server")
	}
}
