package bus

import (
	"bytes"
	"slices"
)

type headerLine struct{ name, value []byte }

// headerLines splits the header block of a stored message. whole says that the block has the one form that
// the server and nats.go read alike: the status line NATS/1.0, then lines with a colon, each of which ends
// in CRLF and holds no other CR or LF, and one empty line, which is the end of the block.
func headerLines(block []byte) (lines []headerLine, whole bool) {
	rest, ok := bytes.CutPrefix(block, []byte("NATS/1.0\r\n"))
	for ok {
		end := bytes.IndexByte(rest, '\n')
		if end <= 0 || rest[end-1] != '\r' || bytes.IndexByte(rest[:end-1], '\r') >= 0 {
			return nil, false
		}
		line := rest[:end-1]
		rest = rest[end+1:]
		if len(line) == 0 {
			return lines, len(rest) == 0
		}
		name, value, named := bytes.Cut(line, []byte(":"))
		if !named {
			return nil, false
		}
		lines = append(lines, headerLine{name, value})
	}
	return nil, false
}

// WrittenByClient says whether a client surely published the message that a stream stores with this header
// block. Whoever may ask the server for a direct get, or may set a stream's republish, can have the server
// store bytes of his choice under a subject on which he may not publish. Such a message has either no header
// at all or the server's own headers behind those of the message that it copies. nats.go does not show the
// latter if the copied block has bytes after an empty line, so the block is judged as it is stored. A
// message that a client published without a header looks like the former, so it is not surely a client's.
func WrittenByClient(block []byte) bool {
	_, written := clientLines(block)
	return written
}

// ClientHeader is the value of the header name in a block that a client surely wrote. A writer that gives
// each of its messages one header, as a write that names the revision it replaces does, is known by it.
func ClientHeader(block []byte, name string) (value string, found bool) {
	lines, written := clientLines(block)
	i := slices.IndexFunc(lines, func(line headerLine) bool { return string(line.name) == name })
	if !written || i < 0 {
		return "", false
	}
	return string(bytes.TrimLeft(lines[i].value, " ")), true
}

func clientLines(block []byte) (lines []headerLine, written bool) {
	lines, whole := headerLines(block)
	return lines, whole && !slices.ContainsFunc(lines, func(line headerLine) bool {
		return slices.Contains(serverWrittenHeaders[:], string(line.name))
	})
}
