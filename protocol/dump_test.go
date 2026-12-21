package protocol

import (
	"io"
	"testing"
)

// Fail on a second read after EOF so a regression cannot spin indefinitely.
type eofOnce struct {
	t      *testing.T
	prefix string
	seen   bool
}

func (r *eofOnce) Read(p []byte) (int, error) {
	if len(r.prefix) > 0 {
		n := copy(p, r.prefix)
		r.prefix = r.prefix[n:]
		return n, nil
	}
	if r.seen {
		r.t.Fatal("dumper read again after EOF")
	}
	r.seen = true
	return 0, io.EOF
}

func TestDumpStopsAtEOF(t *testing.T) {
	for _, name := range []string{redisProtocol, mysqlProtocol, mqttProtocol} {
		for _, side := range []string{ClientSide, ServerSide} {
			t.Run(name+"/"+side, func(t *testing.T) {
				r := &eofOnce{t: t}
				CreateInterop(name).Dump(r, side, 1, true)
				if !r.seen {
					t.Fatal("dumper did not read the stream")
				}
			})
		}
	}
	t.Run("redis/incomplete-command", func(t *testing.T) {
		r := &eofOnce{t: t, prefix: "*1\r\n$4\r\n"}
		CreateInterop(redisProtocol).Dump(r, ClientSide, 1, true)
	})
}
