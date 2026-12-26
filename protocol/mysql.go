package protocol

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/fatih/color"
	"github.com/kevwan/tproxy/display"
)

type mysqlInterop struct{}

const maxDecodeResponseBodySize = 32 * 1 << 10 // Limit 32KB (only result set may reach this limitation.)

var comTypeMap = map[byte]string{
	0x00: "SLEEP",
	0x01: "QUIT",
	0x02: "INIT_DB",
	0x03: "QUERY",
	0x04: "FIELD_LIST",
	0x05: "CREATE_DB",
	0x06: "DROP_DB",
	0x07: "REFRESH",
	0x08: "SHUTDOWN",
	0x09: "STATISTICS",
	0x0a: "PROCESS_INFO",
	0x0b: "CONNECT",
	0x0c: "KILL",
	0x0d: "DEBUG",
	0x0e: "PING",
	0x0f: "TIME",
	0x10: "DELAYED_INSERT",
	0x11: "CHANGE_USER",
	0x12: "BINLOG_DUMP",
	0x13: "TABLE_DUMP",
	0x14: "CONNECT_OUT",
	0x15: "REGISTER_SLAVE",
	0x16: "PREPARE",
	0x17: "EXECUTE",
	0x18: "SEND_LONG_DATA",
	0x19: "CLOSE_STMT",
	0x1a: "RESET_STMT",
	0x1b: "SET_OPTION",
	0x1c: "FETCH",
}

var statusFlagMap = map[uint16]string{
	0x01: "SERVER_STATUS_AUTOCOMMIT",
	0x02: "SERVER_STATUS_COMMAND",
	0x04: "SERVER_STATUS_CONNECTED",
	0x08: "SERVER_STATUS_MORE_RESULTS",
	0x10: "SERVER_STATUS_SESSION_STATE ",
}

type ServerResponse struct {
	PacketLength int
	SequenceID   byte
	Type         byte
	Data         []byte
}

type ResponsePkgType string

const (
	MySQLResponseTypeOK        ResponsePkgType = "OK"
	MySQLResponseTypeError     ResponsePkgType = "Error"
	MySQLResponseTypeEOF       ResponsePkgType = "EOF"
	MySQLResponseTypeResultSet ResponsePkgType = "Result Set"
	MySQLResponseTypeUnknown   ResponsePkgType = "Unknown"
)

func getPkgType(flag byte) ResponsePkgType {
	if flag == 0x00 {
		return MySQLResponseTypeOK
	} else if flag == 0xff {
		return MySQLResponseTypeError
	} else if flag > 0x01 && flag < 0xfa {
		return MySQLResponseTypeResultSet
	} else {
		return MySQLResponseTypeUnknown
	}
}

func readLCInt(buf []byte) ([]byte, uint64, error) {
	if len(buf) == 0 {
		return nil, 0, errors.New("empty buffer")
	}

	lcbyte := buf[0]

	switch {
	case lcbyte == 0xFB: // 0xFB
		return buf[1:], 0, nil
	case lcbyte < 0xFB:
		return buf[1:], uint64(lcbyte), nil
	case lcbyte == 0xFC:
		if len(buf) < 3 {
			return nil, 0, io.ErrUnexpectedEOF
		}
		return buf[3:], uint64(binary.LittleEndian.Uint16(buf[1:3])), nil
	case lcbyte == 0xFD:
		if len(buf) < 4 {
			return nil, 0, io.ErrUnexpectedEOF
		}
		return buf[4:], uint64(buf[1]) | uint64(buf[2])<<8 | uint64(buf[3])<<16, nil
	case lcbyte == 0xFE:
		if len(buf) < 9 {
			return nil, 0, io.ErrUnexpectedEOF
		}
		return buf[9:], binary.LittleEndian.Uint64(buf[1:9]), nil
	default:
		return nil, 0, errors.New("failed reading length encoded integer")
	}
}

func processOkResponse(sequenceId byte, payload []byte) {
	var (
		affectedRows, lastInsertID uint64
		statusFlag                 string
		ok                         bool
		err                        error
		remaining                  []byte
	)
	remaining, affectedRows, err = readLCInt(payload[1:])
	if err != nil {
		display.PrintlnWithTime(color.HiRedString("Failed reading length encoded integer: " + err.Error()))
		return
	}
	remaining, lastInsertID, err = readLCInt(remaining)
	if err != nil {
		display.PrintlnWithTime(color.HiRedString("Failed reading length encoded integer: " + err.Error()))
		return
	}

	if len(remaining) < 4 {
		display.PrintlnWithTime("Truncated MySQL OK packet")
		return
	}

	statusFlag, ok = statusFlagMap[binary.LittleEndian.Uint16(remaining[:2])]
	if !ok {
		statusFlag = "unknown"
	}

	remaining = remaining[2:]

	warningsCount := binary.LittleEndian.Uint16(remaining[:2])

	remaining = remaining[2:]

	display.PrintlnWithTime(
		fmt.Sprintf("[Server -> Client] %d-%s: affectRows: %d, lastInsertID: %d, warningsCount: %d, status: %s, data: %s",
			sequenceId, MySQLResponseTypeOK, affectedRows, lastInsertID, warningsCount, statusFlag, remaining))
}

var sqlStateDescriptions = map[string]string{
	"42000": "Syntax error or access rule violation.",
	"23000": "Integrity constraint violation.",
	"08000": "Connection exception.",
	"28000": "Invalid authorization specification.",
	"42001": "Syntax error in SQL statement.",
}

func mysqlErrorFields(payload []byte) (string, string) {
	if len(payload) >= 9 && payload[3] == '#' {
		return string(payload[4:9]), string(payload[9:])
	}
	return "", string(payload[3:])
}

func processErrorResponse(sequenceId byte, payload []byte) {
	if len(payload) < 3 {
		display.PrintlnWithTime("Truncated MySQL error packet")
		return
	}
	errCode := binary.LittleEndian.Uint16(payload[1:3])
	state, message := mysqlErrorFields(payload)
	description, ok := sqlStateDescriptions[state]
	if !ok {
		description = "Unknown SQLSTATE"
	}
	display.PrintlnWithTime(color.HiYellowString("[Server -> Client] %d-%s: ErrCode: %d, ErrMsg: %s, SqlState: %s %s",
		sequenceId, MySQLResponseTypeError, errCode, message, state, description))
}

func processResultSetResponse(sequenceId byte, payload []byte) {
	display.PrintfWithTime("[Server -> Client] %d-%s: \n %s", sequenceId, MySQLResponseTypeResultSet, hexDump(payload))
}

func insertSpace(hexStr string) string {
	var spaced strings.Builder
	for i := 0; i < len(hexStr); i += 2 {
		spaced.WriteString(hexStr[i:i+2] + " ")
	}
	return spaced.String()
}

func toPrintableASCII(data []byte) string {
	var result strings.Builder
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size == 1 {
			result.WriteByte('.')
			i++
		} else {
			if unicode.IsPrint(r) {
				result.WriteRune(r)
			} else {
				result.WriteByte('.')
			}
			i += size
		}
	}
	return result.String()
}

func hexDump(data []byte) string {
	var result strings.Builder
	const chunkSize = 16

	for i := 0; i < len(data); i += chunkSize {
		end := i + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunk := data[i:end]

		hexStr := hex.EncodeToString(chunk)
		hexStr = insertSpace(hexStr)
		asciiStr := toPrintableASCII(chunk)
		result.WriteString(fmt.Sprintf("%04x  %-48s  |%s|\n", i, hexStr, asciiStr))
	}

	return result.String()
}

func processUnknownResponse(sequenceId byte, payload []byte) {
	display.PrintlnWithTime(fmt.Sprintf("[Server -> Client] %d-%s:\n%s", sequenceId, MySQLResponseTypeUnknown, hexDump(payload)))
}

func dumpMySQLServer(sequenceId byte, payload []byte) {
	switch getPkgType(payload[0]) {
	case MySQLResponseTypeOK:
		processOkResponse(sequenceId, payload)
	case MySQLResponseTypeError:
		processErrorResponse(sequenceId, payload)
	case MySQLResponseTypeResultSet:
		processResultSetResponse(sequenceId, payload)
	case MySQLResponseTypeEOF:
	default:
		processUnknownResponse(sequenceId, payload)
	}

}

func dumpMySQLClient(sequenceID byte, payload []byte) {
	query, _, _ := bytes.Cut(payload[1:], []byte{0})
	if utf8.Valid(query) {
		display.PrintfWithTime("[Client -> Server] %d-%s: %s\n", sequenceID, comTypeMap[payload[0]], query)
	} else {
		display.PrintlnWithTime(color.HiRedString("Invalid Query %v", query))
	}
}

// A full-size physical packet continues into the next one. Skip the entire
// logical message in that case rather than decoding fragments as commands.
func readMySQLPacket(r io.Reader) (byte, []byte, error) {
	var header [4]byte
	for fragmented := false; ; fragmented = true {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if fragmented && err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, nil, err
		}
		size := int(header[0]) | int(header[1])<<8 | int(header[2])<<16
		if fragmented || size > maxDecodeResponseBodySize {
			if _, err := io.CopyN(io.Discard, r, int64(size)); err != nil {
				if err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return 0, nil, err
			}
			if size == 0xffffff {
				continue
			}
			return header[3], nil, nil
		}

		payload := make([]byte, size)
		if _, err := io.ReadFull(r, payload); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, nil, err
		}
		return header[3], payload, nil
	}
}

func (mysql *mysqlInterop) Dump(r io.Reader, source string, id int, quiet bool) {
	for {
		seq, payload, err := readMySQLPacket(r)
		if err != nil {
			if err != io.EOF && !quiet {
				display.PrintfWithTime("[%s-%d] MySQL: %v\n", source, id, err)
			}
			return
		}
		if quiet {
			continue
		}
		if payload == nil {
			display.PrintfWithTime("[%s-%d] MySQL: skipped message over %d bytes\n", source, id, maxDecodeResponseBodySize)
		} else if len(payload) > 0 {
			if source == ClientSide {
				dumpMySQLClient(seq, payload)
			} else {
				dumpMySQLServer(seq, payload)
			}
		}
	}
}
