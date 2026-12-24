package agentwire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
)

const frameHeader = 4

type FrameTooLargeError struct {
	Size  int
	Limit int
}

func (e FrameTooLargeError) Error() string {
	return fmt.Sprintf("a frame of %d bytes is past its limit of %d", e.Size, e.Limit)
}

func WriteFrame(w io.Writer, payload []byte, limit int) error {
	if len(payload) > limit {
		return FrameTooLargeError{Size: len(payload), Limit: limit}
	}
	if wireLimit := uint64(math.MaxUint32); uint64(len(payload)) > wireLimit {
		return FrameTooLargeError{Size: len(payload), Limit: int(wireLimit)}
	}
	var header [frameHeader]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	frame := net.Buffers{header[:], payload}
	n, err := frame.WriteTo(w)
	if err == nil && n != frameHeader+int64(len(payload)) {
		return io.ErrShortWrite
	}
	return err
}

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
