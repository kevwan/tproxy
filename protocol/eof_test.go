package protocol

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestCommandDumpExit(t *testing.T) {
	for name, data := range map[string]string{
		redisProtocol: "*1\r\n$4\r\nPING\r\n",
		mqttProtocol:  "\xc0\x00",
	} {
		for kind, input := range map[string]io.Reader{
			"empty":     strings.NewReader(""),
			"truncated": strings.NewReader(data[:len(data)/2]),
			"final":     iotest.DataErrReader(strings.NewReader(data)),
			"error":     iotest.ErrReader(io.ErrClosedPipe),
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				done := make(chan struct{})
				go func() {
					defer close(done)
					CreateInterop(name).Dump(input, ClientSide, 1, false)
				}()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("Dump failed to exit")
				}
			})
		}
	}
}

func TestRedisCommandLimit(t *testing.T) {
	// A stream of short arguments must also respect the display limit.
	command := "*3\r\n" + strings.Repeat("$524288\r\n"+strings.Repeat("a", bufferSize/2)+"\r\n", 3)
	r := strings.NewReader(command)
	CreateInterop(redisProtocol).Dump(r, ClientSide, 1, false)
	if r.Len() == 0 {
		t.Fatal("parser kept reading after the command exceeded the display limit")
	}
}
