package protocol

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestDumpFinalRead(t *testing.T) {
	for _, name := range []string{"", textProtocol, http2Protocol, grpcProtocol} {
		for _, data := range []string{"", "short", "\x00\x00\x04\x08\x00\x00\x00\x00\x01"} {
			t.Run(name, func(t *testing.T) {
				done := make(chan struct{})
				go func() {
					defer close(done)
					r := iotest.DataErrReader(strings.NewReader(data))
					CreateInterop(name).Dump(r, ServerSide, 1, false)
				}()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("Dump did not return at EOF")
				}
			})
		}
	}
}

func TestHTTP2ShortFields(t *testing.T) {
	for _, frame := range []string{
		"\x00\x00\x00\x08\x00\x00\x00\x00\x01",     // missing window increment
		"\x00\x00\x00\x01\x08\x00\x00\x00\x01",     // missing pad length
		"\x00\x00\x01\x01\x08\x00\x00\x00\x01\xff", // excessive padding
		"\x00\x00\x04\x01\x20\x00\x00\x00\x01abcd", // short priority
	} {
		r := io.MultiReader(iotest.OneByteReader(strings.NewReader(http2Preface)), strings.NewReader(frame))
		CreateInterop(http2Protocol).Dump(r, ClientSide, 1, false)
	}
}

func TestDatabaseDumpClosesWithPipe(t *testing.T) {
	for name, payload := range map[string]string{
		mysqlProtocol: "\x01\x00\x00\x00\x0e",
		mongoProtocol: "\x14\x00\x00\x00" + strings.Repeat("\x00", 16),
	} {
		for _, n := range []int{0, len(payload) - 1, len(payload)} {
			t.Run(name, func(t *testing.T) {
				r, w := io.Pipe()
				defer r.Close()
				defer w.Close()
				done := make(chan struct{})
				go func() {
					defer close(done)
					CreateInterop(name).Dump(r, ClientSide, 1, false)
				}()
				go func() {
					defer w.Close()
					io.WriteString(w, payload[:n])
				}()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("parser did not return after pipe closed")
				}
			})
		}
	}
}

func TestMongoProtocolNames(t *testing.T) {
	for _, name := range []string{mongoProtocol, mongoDBProtocol} {
		parser := CreateInterop(name)
		if _, ok := parser.(*mongoInterop); !ok {
			t.Errorf("protocol %q selected %T", name, parser)
		}
	}
}
