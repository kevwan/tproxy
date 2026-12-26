package main

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

func loopbackListener(t *testing.T) *net.TCPListener {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	if err := l.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestProxyHalfClose(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		serverFirst, quiet, reset bool
	}{
		{name: "client EOF before delayed reply", quiet: true},
		{name: "client EOF after parser exit"},
		{name: "server EOF before upload", serverFirst: true},
		{name: "server reset", reset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			front, back := loopbackListener(t), loopbackListener(t)
			client, err := net.DialTCP("tcp4", nil, front.Addr().(*net.TCPAddr))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			incoming, err := front.AcceptTCP()
			if err != nil {
				t.Fatal(err)
			}
			defer incoming.Close()

			oldSettings, oldStat := settings, stat
			defer func() { settings, stat = oldSettings, oldStat }()
			settings = Settings{Remote: back.Addr().String(), Quiet: tc.quiet, Protocol: "mongo",
				Delay: time.Millisecond, UpLimit: 1 << 20, DownLimit: 1 << 20}
			counter := NewConnCounter().(*connCounter)
			stat = counter
			pair := NewPairedConnection(1, incoming)
			done := make(chan struct{})
			go func() {
				defer close(done)
				pair.process()
			}()
			defer func() {
				incoming.Close()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("proxy did not stop during cleanup")
				}
			}()
			server, err := back.AcceptTCP()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			for _, c := range []*net.TCPConn{client, server} {
				if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			first, second := client, server
			if tc.serverFirst {
				first, second = server, client
			}
			transfer := func(from, to *net.TCPConn, want []byte) {
				t.Helper()
				if _, err := from.Write(want); err != nil {
					t.Fatal(err)
				}
				if err := from.CloseWrite(); err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(to)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("received %d of %d bytes, err = %v", len(got), len(want), err)
				}
			}
			if tc.reset {
				if err := server.SetLinger(0); err != nil {
					t.Fatal(err)
				}
				server.Close()
			} else {
				// An invalid MongoDB header stops the observer well before the last write.
				transfer(first, second, bytes.Repeat([]byte("request!"), 16384))
				transfer(second, first, bytes.Repeat([]byte("response"), 16384))
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("proxy did not stop")
			}
			if counter.total != 1 || counter.concurrent != 0 {
				t.Fatalf("total = %d, active = %d", counter.total, counter.concurrent)
			}
		})
	}
}
