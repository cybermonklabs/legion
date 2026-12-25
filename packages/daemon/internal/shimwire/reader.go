package shimwire

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
)

var ErrLineTooLong = errors.New("shimwire: line exceeds the plain-frame limit")

const maxLineBytes = MaxFrameBytes - 1

const readBufferBytes = 64 << 10

type Reader struct {
	src *bufio.Reader
	acc []byte
	err error
}

func NewReader(src io.Reader) *Reader {
	return &Reader{src: bufio.NewReaderSize(src, readBufferBytes)}
}

func (r *Reader) ReadLine() ([]byte, error) {
	line, _, err := r.ReadLineWithOriginal()
	return line, err
}

func (r *Reader) ReadLauncherCommand() (Frame, error) {
	var chunks Reassembler
	for {
		line, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		frame, err := Decode(line)
		if err != nil {
			return nil, err
		}
		chunk, ok := frame.(RPCChunk)
		if !ok {
			if err := chunks.Interrupt(); err != nil {
				return nil, err
			}
			return frame, nil
		}
		payload, err := chunks.Push(chunk)
		if err != nil {
			return nil, err
		}
		if payload == nil {
			continue
		}
		assembled, err := Decode(payload)
		if err != nil {
			return nil, err
		}
		work, ok := assembled.(WorkspaceWork)
		if !ok || len(work.OriginTips) == 0 || work.ID != chunk.ChunkID {
			return nil, fmt.Errorf("%w: launcher chunks must carry an origin comparison with their request id", ErrChunkPayload)
		}
		return work, nil
	}
}

func (r *Reader) ReadLineWithOriginal() ([]byte, []byte, error) {
	if r.err != nil {
		return nil, nil, r.err
	}
	for {
		slice, err := r.src.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(r.acc)+len(slice) > maxLineBytes {
				r.err = fmt.Errorf("%w of %d bytes", ErrLineTooLong, MaxFrameBytes)
				r.acc = nil
				return nil, nil, r.err
			}
			r.acc = append(r.acc, slice...)
			continue
		}
		if err != nil {
			r.err = err
			r.acc = nil
			return nil, nil, err
		}
		line := slice
		if len(r.acc) > 0 {
			if len(r.acc)+len(slice) > maxLineBytes+1 {
				r.err = fmt.Errorf("%w of %d bytes", ErrLineTooLong, MaxFrameBytes)
				r.acc = nil
				return nil, nil, r.err
			}
			r.acc = append(r.acc, slice...)
			line = r.acc
			r.acc = r.acc[:0]
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			return trimmed, line[:len(line)-1], nil
		}
	}
}
