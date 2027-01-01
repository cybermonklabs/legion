package bus

import (
	"bytes"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
)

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
	i := slices.IndexFunc(lines, func(line copyrules.HeaderLine) bool { return string(line.Name) == name })
	if !written || i < 0 {
		return "", false
	}
	return string(bytes.TrimLeft(lines[i].Value, " ")), true
}

func clientLines(block []byte) (lines []copyrules.HeaderLine, written bool) {
	lines, whole := copyrules.HeaderLines(block)
	return lines, whole && !slices.ContainsFunc(lines, func(line copyrules.HeaderLine) bool {
		return slices.Contains(serverWrittenHeaders[:], string(line.Name))
	})
}
