package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"

	"github.com/fatih/color"
	"github.com/kevwan/tproxy/display"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"
)

const (
	OpReply        = 1    // Reply to a client request. responseTo is set.
	OpUpdate       = 2001 // Update document.
	OpInsert       = 2002 // Insert new document.
	Reserved       = 2003 // Formerly used for OP_GET_BY_OID.
	OpQuery        = 2004 // Query a collection.
	OpGetMore      = 2005 // Get more data from a query. See Cursors.
	OpDelete       = 2006 // Delete documents.
	OpKillCursors  = 2007 // Notify database that the client has finished with the cursor.
	OpCommand      = 2010 // Cluster internal protocol representing a command request.
	OpCommandreply = 2011 // Cluster internal protocol representing a reply to an OP_COMMAND.
	OpMsg          = 2013 // Send a message using the format introduced in MongoDB 3.6.
)

type mongoInterop struct {
}

type packet struct {
	OpCode  int // request type
	Payload []byte
}

func (mongo *mongoInterop) Dump(r io.Reader, source string, id int, quiet bool) {
	if quiet || source != ClientSide {
		_, _ = io.Copy(io.Discard, r)
		return
	}
	for {
		pk, err := parsePacket(r)
		if err != nil {
			if err != io.EOF {
				display.PrintfWithTime("[%s-%d] MongoDB: %v\n", source, id, err)
			}
			return
		}
		if err := resolveClientPacket(pk); err != nil {
			display.PrintfWithTime("[%s-%d] MongoDB: %v\n", source, id, err)
		}
	}
}

func resolveClientPacket(pk *packet) error {
	r := mongoReader{data: pk.Payload}
	var msg string
	switch pk.OpCode {
	case OpUpdate:
		_ = r.int32()
		fullCollectionName := r.cstring()
		_ = r.int32()
		selector := r.document()
		update := r.document()

		msg = fmt.Sprintf(" [Update] [coll:%s] %v %v",
			fullCollectionName,
			selector,
			update,
		)

	case OpInsert:
		_ = r.int32()
		fullCollectionName := r.cstring()
		command := r.document()

		msg = fmt.Sprintf(" [Insert] [coll:%s] %v",
			fullCollectionName,
			command,
		)

	case OpQuery:
		_ = r.int32()
		fullCollectionName := r.cstring()
		_ = r.int32()
		_ = r.int32()

		command := r.document()
		selector := r.optionalDocument()

		msg = fmt.Sprintf(" [Query] [coll:%s] %v %v",
			fullCollectionName,
			command,
			selector,
		)

	case OpCommand:
		database := r.cstring()
		commandName := r.cstring()
		metaData := r.document()
		commandArgs := r.document()
		inputDocs := r.optionalDocument()

		msg = fmt.Sprintf(" [Command] [DB:%s] [Cmd:%s] %v %v %v",
			database,
			commandName,
			metaData,
			commandArgs,
			inputDocs,
		)

	case OpGetMore:
		_ = r.int32()
		fullCollectionName := r.cstring()
		numberToReturn := r.int32()
		cursorId := r.int64()

		msg = fmt.Sprintf(" [Query more] [coll:%s] [num of reply:%v] [cursor:%v]",
			fullCollectionName,
			numberToReturn,
			cursorId,
		)

	case OpDelete:
		_ = r.int32()
		fullCollectionName := r.cstring()
		_ = r.int32()
		selector := r.document()

		msg = fmt.Sprintf(" [Delete] [coll:%s] %v",
			fullCollectionName,
			selector,
		)

	default:
		return nil
	}
	if r.err != nil {
		return r.err
	}
	display.PrintlnWithTime(color.HiBlueString("| cli -> ser |") + msg)
	return nil
}

const (
	maxMongoMessage  = 48_000_000
	maxMongoDocument = 16 << 20
)

func parsePacket(r io.Reader) (*packet, error) {
	var header [16]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	length := binary.LittleEndian.Uint32(header[:])
	if length < 16 || length > maxMongoMessage {
		return nil, fmt.Errorf("invalid message length %d", length)
	}
	var body bytes.Buffer
	if _, err := io.CopyN(&body, r, int64(length)-16); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return &packet{OpCode: int(binary.LittleEndian.Uint32(header[12:])), Payload: body.Bytes()}, nil
}

// The first invalid field stops all subsequent reads within this packet.
type mongoReader struct {
	data []byte
	err  error
}

func (r *mongoReader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.data) {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	b := r.data[:n]
	r.data = r.data[n:]
	return b
}

func (r *mongoReader) int32() int32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return int32(binary.LittleEndian.Uint32(b))
}

func (r *mongoReader) int64() int64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return int64(binary.LittleEndian.Uint64(b))
}

func (r *mongoReader) cstring() string {
	if r.err != nil {
		return ""
	}
	n := bytes.IndexByte(r.data, 0)
	if n < 0 {
		r.err = io.ErrUnexpectedEOF
		return ""
	}
	return string(r.take(n + 1)[:n])
}

func (r *mongoReader) optionalDocument() string {
	if len(r.data) == 0 {
		return ""
	}
	return r.document()
}

func (r *mongoReader) document() string {
	if r.err != nil {
		return ""
	}
	if len(r.data) < 4 {
		r.err = io.ErrUnexpectedEOF
		return ""
	}
	n := binary.LittleEndian.Uint32(r.data)
	if n < 5 || n > maxMongoDocument {
		r.err = fmt.Errorf("invalid BSON length %d", n)
		return ""
	}
	doc := r.take(int(n))
	if r.err != nil {
		return ""
	}
	if !validBSONDepth(doc, 100) {
		r.err = fmt.Errorf("malformed or excessively nested BSON document")
		return ""
	}
	var value bson.M
	if r.err = bson.Unmarshal(doc, &value); r.err != nil {
		return ""
	}
	b, err := json.Marshal(value)
	r.err = err
	return string(b)
}

// Check nested containers before the driver recursively unmarshals them.
func validBSONDepth(doc []byte, remaining int) bool {
	if remaining == 0 || len(doc) < 5 || doc[len(doc)-1] != 0 {
		return false
	}
	for fields := doc[4 : len(doc)-1]; len(fields) > 0; {
		typ, _, data, ok := bsoncore.ReadHeader(fields)
		if !ok {
			return false
		}
		value, rest, ok := bsoncore.ReadValue(data, typ)
		if !ok {
			return false
		}
		fields = rest
		switch typ {
		case bsoncore.TypeEmbeddedDocument, bsoncore.TypeArray:
			if !validBSONDepth(value.Data, remaining-1) {
				return false
			}
		case bsoncore.TypeCodeWithScope:
			_, scope, _, ok := bsoncore.ReadCodeWithScope(value.Data)
			if !ok || !validBSONDepth(scope, remaining-1) {
				return false
			}
		}
	}
	return true
}
