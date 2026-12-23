package protocol

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

func TestGrpcExplainerNestedLongMessage(t *testing.T) {
	// inner message: 100 varint fields (#2), 200 bytes in total,
	// so the length prefix of the enclosing bytes field takes 2 bytes.
	var inner []byte
	for i := 0; i < 100; i++ {
		inner = protowire.AppendTag(inner, 2, protowire.VarintType)
		inner = protowire.AppendVarint(inner, 1)
	}
	if len(inner) < 128 {
		t.Fatalf("inner message too short: %d", len(inner))
	}

	var msg []byte
	msg = protowire.AppendTag(msg, 1, protowire.BytesType)
	msg = protowire.AppendBytes(msg, inner)

	frame := []byte{0, 0, 0, 0, 0}
	frame[1] = byte(len(msg) >> 24)
	frame[2] = byte(len(msg) >> 16)
	frame[3] = byte(len(msg) >> 8)
	frame[4] = byte(len(msg))
	frame = append(frame, msg...)

	var g grpcExplainer
	got := g.explain(frame)
	want := "#1:\n" + strings.Repeat("  #2: (varint)\n", 100)
	if got != want {
		t.Fatalf("explain() = %q, want %q", got, want)
	}
}
