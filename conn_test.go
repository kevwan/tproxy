package main

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kevwan/tproxy/protocol"
)

type dumpFunc func(io.Reader)

func (f dumpFunc) Dump(r io.Reader, _ string, _ int, _ bool) { f(r) }

func TestMirrorLifecycle(t *testing.T) {
	old := settings
	defer func() { settings = old }()
	input := bytes.Repeat([]byte("payload"), 16384)
	for _, mode := range []string{"early", "slow", "quiet"} {
		t.Run(mode, func(t *testing.T) {
			settings.Quiet = mode == "quiet"
			c := NewPairedConnection(1, nil)
			var dst, mirror bytes.Buffer
			done := make(chan struct{})
			factory := func(string) protocol.Interop {
				if settings.Quiet {
					t.Error("created parser in quiet mode")
				}
				return dumpFunc(func(r io.Reader) {
					defer close(done)
					if mode == "early" {
						r.Read(make([]byte, 1))
						return
					}
					time.Sleep(time.Millisecond)
					if _, err := mirror.ReadFrom(r); err != nil {
						t.Error(err)
					}
				})
			}
			result := make(chan error, 1)
			go func() {
				result <- c.copyData(&dst, struct{ io.Reader }{bytes.NewReader(input)}, protocol.ClientSide, 0, factory)
			}()
			select {
			case err := <-result:
				if err != nil || !bytes.Equal(dst.Bytes(), input) {
					t.Fatalf("forwarded %d bytes, err=%v", dst.Len(), err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("copy blocked")
			}
			if mode != "quiet" {
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("parser blocked")
				}
				if mode == "slow" && !bytes.Equal(mirror.Bytes(), input) {
					t.Fatal("incomplete mirror")
				}
			}
		})
	}
}

func TestMirrorRepeatedEOF(t *testing.T) {
	old := settings
	defer func() { settings = old }()
	settings.Quiet = false
	for i := range 1000 {
		done := make(chan error, 1)
		create := func(string) protocol.Interop {
			return dumpFunc(func(r io.Reader) {
				_, err := io.Copy(io.Discard, r)
				done <- err
			})
		}
		c := NewPairedConnection(i, nil)
		if err := c.copyData(io.Discard, bytes.NewReader(nil), protocol.ServerSide, 0, create); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("parser %d did not finish", i)
		}
	}
}

func TestStopCancelsDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewPairedConnection(1, nil)
		var dst bytes.Buffer
		w := newDelayedWriter(&dst, 3*time.Second, c.ctx.Done())
		done := make(chan error, 1)
		go func() {
			_, err := w.Write([]byte("pending"))
			done <- err
		}()
		synctest.Wait()
		c.stop()
		select {
		case err := <-done:
			if !errors.Is(err, errClientCanceled) || dst.Len() != 0 {
				t.Fatalf("err=%v bytes=%d", err, dst.Len())
			}
		case <-time.After(time.Second):
			t.Fatal("delay was not interrupted")
		}
	})
}

func TestPacedCopy(t *testing.T) {
	old := settings
	defer func() { settings = old }()
	settings.Quiet = true
	synctest.Test(t, func(t *testing.T) {
		c := NewPairedConnection(1, nil)
		defer c.stop()
		for _, tc := range []struct {
			limit int64
			size  int
			want  time.Duration
		}{
			{0, 65536, 0},
			{1, 1, 0},
			{1, 3, 2 * time.Second},
			{1024, 1024, 0},
			{1024, 2048, time.Second},
			{1024, 2560, 1500 * time.Millisecond},
		} {
			data := bytes.Repeat([]byte("a"), tc.size)
			var dst bytes.Buffer
			start := time.Now()
			err := c.copyData(&dst, bytes.NewReader(data), protocol.ClientSide, tc.limit, nil)
			elapsed := time.Since(start)
			if err != nil || !bytes.Equal(dst.Bytes(), data) || (elapsed-tc.want).Abs() > time.Millisecond {
				t.Fatalf("limit=%d size=%d copied=%d elapsed=%v want=%v err=%v", tc.limit, tc.size, dst.Len(), elapsed, tc.want, err)
			}
		}
	})
}

func TestStopCancelsBothRates(t *testing.T) {
	old := settings
	defer func() { settings = old }()
	settings.Quiet = true
	synctest.Test(t, func(t *testing.T) {
		c := NewPairedConnection(1, nil)
		var up, down bytes.Buffer
		done := make(chan error, 2)
		for _, tc := range []struct {
			dst   *bytes.Buffer
			tag   string
			limit int64
		}{
			{&up, protocol.ClientSide, 1024},
			{&down, protocol.ServerSide, 512},
		} {
			go func() { done <- c.copyData(tc.dst, bytes.NewReader(make([]byte, 2048)), tc.tag, tc.limit, nil) }()
		}
		synctest.Wait()
		start := time.Now()
		c.stop()
		for range 2 {
			if err := <-done; !errors.Is(err, errClientCanceled) {
				t.Fatalf("got %v", err)
			}
		}
		if up.Len() != 1024 || down.Len() != 512 || time.Since(start) != 0 {
			t.Fatalf("up=%d down=%d elapsed=%v", up.Len(), down.Len(), time.Since(start))
		}
	})
}

func TestStopUnblocksMirror(t *testing.T) {
	old := settings
	defer func() { settings = old }()
	settings.Quiet = false
	synctest.Test(t, func(t *testing.T) {
		c := NewPairedConnection(1, nil)
		release := make(chan struct{})
		defer close(release)
		create := func(string) protocol.Interop { return dumpFunc(func(io.Reader) { <-release }) }
		done := make(chan error, 1)
		var dst bytes.Buffer
		src := struct{ io.Reader }{bytes.NewReader(make([]byte, 65536))}
		go func() { done <- c.copyData(&dst, src, protocol.ClientSide, 0, create) }()
		synctest.Wait()
		first := dst.Len()
		if first == 0 || first >= 65536 {
			t.Fatalf("unexpected first write %d", first)
		}
		c.stop()
		select {
		case err := <-done:
			if !errors.Is(err, errClientCanceled) || dst.Len() != first {
				t.Fatalf("copied=%d err=%v", dst.Len(), err)
			}
		case <-time.After(time.Second):
			t.Fatal("copy still blocked by parser")
		}
	})
}

func TestListenAddress(t *testing.T) {
	for host, want := range map[string]string{
		"localhost":     "localhost:80",
		"127.0.0.1":     "127.0.0.1:80",
		"::1":           "[::1]:80",
		"[::1]":         "[::1]:80",
		"fe80::1%en0":   "[fe80::1%en0]:80",
		"[fe80::1%en0]": "[fe80::1%en0]:80",
	} {
		if got := listenAddress(host, 80); got != want {
			t.Errorf("host %q: got %q, want %q", host, got, want)
		}
	}
}
