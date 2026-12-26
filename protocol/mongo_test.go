package protocol

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"testing/iotest"
)

func TestReadBson2Json(t *testing.T) {
	// A wire-format BSON document containing a string, int32, and boolean.
	doc := []byte{
		42, 0, 0, 0,
		2, 'n', 'a', 'm', 'e', 0, 7, 0, 0, 0, 't', 'p', 'r', 'o', 'x', 'y', 0,
		16, 'c', 'o', 'u', 'n', 't', 0, 42, 0, 0, 0,
		8, 'a', 'c', 't', 'i', 'v', 'e', 0, 1,
		0,
	}
	want := `{"active":true,"count":42,"name":"tproxy"}`
	r := mongoReader{data: doc}
	if got := r.document(); r.err != nil || got != want {
		t.Fatalf("document() = %s, want %s, err = %v", got, want, r.err)
	}
}

func TestMongoFraming(t *testing.T) {
	wire := make([]byte, 16)
	binary.LittleEndian.PutUint32(wire[12:], OpQuery)
	wire = append(wire, []byte("\x00\x00\x00\x00db.coll\x00")...)
	wire = append(wire, make([]byte, 8)...)
	wire = append(wire, 5, 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(wire, uint32(len(wire)))
	for i := 1; i < len(wire); i++ {
		if _, err := parsePacket(bytes.NewReader(wire[:i])); err != io.ErrUnexpectedEOF {
			t.Fatalf("cut %d: %v", i, err)
		}
		r := io.MultiReader(bytes.NewReader(wire[:i]), bytes.NewReader(wire[i:]), bytes.NewReader(wire))
		for range 2 {
			p, err := parsePacket(r)
			if err != nil || !bytes.Equal(p.Payload, wire[16:]) {
				t.Fatalf("split %d: %v", i, err)
			}
		}
	}
	p, err := parsePacket(iotest.DataErrReader(bytes.NewReader(wire)))
	if err != nil {
		t.Fatal(err)
	}
	if err := resolveClientPacket(p); err != nil {
		t.Fatal(err)
	}
	for i := range p.Payload {
		if err := resolveClientPacket(&packet{OpCode: OpQuery, Payload: p.Payload[:i]}); err == nil {
			t.Fatalf("accepted payload cut at %d", i)
		}
	}
	for _, n := range []uint32{0, 15, maxMongoMessage + 1, 0xffffffff} {
		binary.LittleEndian.PutUint32(wire, n)
		if _, err := parsePacket(bytes.NewReader(wire)); err == nil {
			t.Fatalf("accepted %d", n)
		}
	}
}

func TestMongoMalformedBSON(t *testing.T) {
	for _, b := range [][]byte{{}, {4, 0, 0, 0}, {5, 0, 0, 0, 1}, {6, 0, 0, 0, 0}, {255, 255, 255, 255}} {
		r := mongoReader{data: b}
		r.document()
		if r.err == nil {
			t.Fatalf("accepted %x", b)
		}
	}
}

func FuzzMongoPacket(f *testing.F) {
	f.Add(make([]byte, 16))
	f.Add([]byte("\x15\x00\x00\x00" + "\x00\x00\x00\x00" + "\x00\x00\x00\x00" + "\xd2\x07\x00\x00" + "\x05\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := parsePacket(bytes.NewReader(b))
		if err == nil {
			r := mongoReader{data: p.Payload}
			r.document()
		}
	})
}

func TestMongoDepth(t *testing.T) {
	doc := []byte{5, 0, 0, 0, 0}
	for i := 1; i <= 100; i++ {
		doc = append(append([]byte{0, 0, 0, 0, 3, 'x', 0}, doc...), 0)
		binary.LittleEndian.PutUint32(doc, uint32(len(doc)))
		if validBSONDepth(doc, 100) != (i < 100) {
			t.Fatalf("depth %d", i+1)
		}
	}
}
