package agentwire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
)

// A frame is a payload's length as 4 big-endian bytes, then the payload: one JSON document. The
// length comes first so a reader knows a frame's size before it reads any of it, and refuses one
// past its limit at the header, holding none of it in memory; a newline-delimited stream would
// have to read up to the limit before it could tell. JSON never needs a delimiter of its own
// inside a frame, so any payload travels as it is.

// frameHeader is the size of a frame's length prefix.
const frameHeader = 4

// FrameTooLargeError is a frame whose header names more bytes than its reader's or writer's limit.
// Its payload was not read.
type FrameTooLargeError struct {
	Size  int
	Limit int
}

func (e FrameTooLargeError) Error() string {
	return fmt.Sprintf("a frame of %d bytes is past its limit of %d", e.Size, e.Limit)
}

// WriteFrame writes payload as one frame, refusing a payload past limit before it writes any of
// it.
func WriteFrame(w io.Writer, payload []byte, limit int) error {
	if len(payload) > limit {
		return FrameTooLargeError{Size: len(payload), Limit: limit}
	}
	if wireLimit := uint64(math.MaxUint32); uint64(len(payload)) > wireLimit {
		return FrameTooLargeError{Size: len(payload), Limit: int(wireLimit)}
	}
	var header [frameHeader]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	// A native socket can send the prefix and payload together without a payload copy.
	frame := net.Buffers{header[:], payload}
	n, err := frame.WriteTo(w)
	if err == nil && n != frameHeader+int64(len(payload)) {
		return io.ErrShortWrite
	}
	return err
}

// ReadFrame reads one frame of at most limit bytes. A frame whose header names more is a
// FrameTooLargeError, and nothing past its header is read. A stream that ends inside a frame is
// io.ErrUnexpectedEOF, and one that ends before it is io.EOF.
func ReadFrame(r io.Reader, limit int) ([]byte, error) {
	var header [frameHeader]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if limit < 0 || uint64(size) > uint64(limit) {
		return nil, FrameTooLargeError{Size: int(size), Limit: limit}
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return payload, nil
}
