package protocol

import (
	"bytes"
	"io"
	"testing"
	"testing/iotest"
)

func TestMySQLFraming(t *testing.T) {
	wire := []byte{3, 0, 0, 7, 3, 'O', 'K'}
	for i := 1; i < len(wire); i++ {
		if _, _, err := readMySQLPacket(bytes.NewReader(wire[:i])); err != io.ErrUnexpectedEOF {
			t.Fatalf("cut %d: %v", i, err)
		}
		r := io.MultiReader(bytes.NewReader(wire[:i]), bytes.NewReader(wire[i:]), bytes.NewReader(wire))
		for range 2 {
			seq, body, err := readMySQLPacket(r)
			if err != nil || seq != 7 || !bytes.Equal(body, wire[4:]) {
				t.Fatalf("split %d: seq=%d body=%x err=%v", i, seq, body, err)
			}
		}
	}
	for _, source := range []string{ClientSide, ServerSide} {
		for _, p := range [][]byte{nil, {0}, {0, 1, 2, 3}, {0, 0xfc}, {0, 0xfe}, {0xff}, {0xff, 0, 0, '#'}} {
			data := append([]byte{byte(len(p)), 0, 0, 0}, p...)
			CreateInterop(mysqlProtocol).Dump(iotest.DataErrReader(bytes.NewReader(data)), source, 1, false)
		}
	}
}

func TestMySQLSkipLargeMessage(t *testing.T) {
	for _, size := range []int{maxDecodeResponseBodySize + 1, 0xffffff} {
		header := []byte{byte(size), byte(size >> 8), byte(size >> 16), 0}
		var tail []byte
		if size == 0xffffff {
			tail = []byte{1, 0, 0, 1, 3}
		}
		r := io.MultiReader(bytes.NewReader(header), bytes.NewReader(make([]byte, size)), bytes.NewReader(tail), bytes.NewReader([]byte{1, 0, 0, 2, 14}))
		if _, b, err := readMySQLPacket(r); err != nil || b != nil {
			t.Fatalf("skip: %v", err)
		}
		if seq, b, err := readMySQLPacket(r); err != nil || seq != 2 || !bytes.Equal(b, []byte{14}) {
			t.Fatalf("lost next packet: %x %v", b, err)
		}
	}
}

func TestMySQLFields(t *testing.T) {
	for prefix, n := range map[byte]int{0xfc: 3, 0xfd: 4, 0xfe: 9} {
		for i := 1; i < n; i++ {
			b := make([]byte, i)
			b[0] = prefix
			if _, _, err := readLCInt(b); err == nil {
				t.Fatalf("accepted %x", b)
			}
		}
	}
	b := []byte{0xfd, 1, 2, 3, 7}
	rest, n, err := readLCInt(b)
	if err != nil || n != 0x030201 || !bytes.Equal(rest, []byte{7}) {
		t.Fatalf("n=%d rest=%x err=%v", n, rest, err)
	}
	state, msg := mysqlErrorFields([]byte("\xff\x28\x04#42000syntax error"))
	if state != "42000" || sqlStateDescriptions[state] == "" || msg != "syntax error" {
		t.Fatal(state, msg)
	}
}

func FuzzMySQLPacket(f *testing.F) {
	f.Add([]byte{3, 0, 0, 7, 3, 'O', 'K'})
	f.Add([]byte{0xff, 0xff, 0xff, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		_, payload, err := readMySQLPacket(bytes.NewReader(b))
		if err == nil && len(payload) > 0 {
			readLCInt(payload)
		}
	})
}
