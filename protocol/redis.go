package protocol

import (
	"bufio"
	"io"
	"strconv"
	"strings"

	"github.com/kevwan/tproxy/display"
)

type redisInterop struct{}

func (red *redisInterop) Dump(r io.Reader, source string, id int, quiet bool) {
	if quiet || source == ServerSide {
		_, _ = io.Copy(io.Discard, r)
		return
	}

	lines := bufio.NewScanner(r)
	lines.Buffer(nil, bufferSize)
	for lines.Scan() {
		line := lines.Text()
		if !strings.HasPrefix(line, "*") {
			continue
		}
		count, err := strconv.Atoi(line[1:])
		if err != nil || count <= 0 {
			continue
		}

		var cmd strings.Builder
		for i := 0; i < count; i++ {
			// Each command argument has a length line followed by its value.
			if !lines.Scan() || !lines.Scan() {
				err := lines.Err()
				if err == nil {
					err = io.ErrUnexpectedEOF
				}
				display.PrintfWithTime("[%s-%d] redis: %v\n", source, id, err)
				return
			}
			if cmd.Len()+1+len(lines.Bytes()) > bufferSize {
				display.PrintfWithTime("[%s-%d] redis: command exceeds display limit\n", source, id)
				return
			}
			if i > 0 {
				cmd.WriteByte(' ')
			}
			cmd.Write(lines.Bytes())
		}
		display.PrintlnWithTime(cmd.String())
	}
	if err := lines.Err(); err != nil {
		display.PrintfWithTime("[%s-%d] redis: %v\n", source, id, err)
	}
}
