package main

import (
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
)

// Each test owns both endpoints. synctest also waits for the dump goroutines
// spawned by the handlers, so a missing pipe close fails as a deadlock.
func TestConnectionGoroutinesAreReleased(t *testing.T) {
	for _, proto := range []string{"default", "redis", "mysql", "mqtt"} {
		t.Run(proto, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				previousSettings, previousStat := settings, stat
				settings, stat = Settings{Protocol: proto, Quiet: true}, NilPrinter{}
				defer func() { settings, stat = previousSettings, previousStat }()

				client, front := net.Pipe()
				back, server := net.Pipe()
				c := NewPairedConnection(1, front)
				c.svrConn = back

				var handlers sync.WaitGroup
				handlers.Go(c.handleClientMessage)
				handlers.Go(c.handleServerMessage)
				defer handlers.Wait()
				defer server.Close()
				defer client.Close()

				if proto == "default" {
					checkForwarded(t, client, server)
					checkForwarded(t, server, client)
				}
				synctest.Wait()
				if err := client.Close(); err != nil {
					t.Fatal(err)
				}
				if _, err := server.Read(make([]byte, 1)); err != io.EOF {
					t.Fatalf("server read after client close = %v, want EOF", err)
				}
			})
		})
	}
}

func checkForwarded(t *testing.T, from, to net.Conn) {
	t.Helper()
	const msg = "hello"
	errc := make(chan error, 1)
	go func() {
		_, err := io.WriteString(from, msg)
		errc <- err
	}()
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(to, buf); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if string(buf) != msg {
		t.Fatalf("forwarded %q, want %q", buf, msg)
	}
}
