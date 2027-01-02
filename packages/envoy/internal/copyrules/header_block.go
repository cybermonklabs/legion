package copyrules

import "bytes"

// HeaderLine is one line of a stored header block. Both slices borrow the block.
type HeaderLine struct{ Name, Value []byte }

// HeaderLines splits the header block of a stored message. whole says that the block has the one form that
// the server and nats.go read alike: the status line NATS/1.0, then lines with a colon, each of which ends
// in CRLF and holds no other CR or LF, and one empty line, which is the end of the block.
func HeaderLines(block []byte) (lines []HeaderLine, whole bool) {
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
		lines = append(lines, HeaderLine{name, value})
	}
	return nil, false
}
