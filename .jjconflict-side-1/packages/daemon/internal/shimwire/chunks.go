package shimwire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"
)

var (
	ErrChunkMetadata    = errors.New("shimwire: invalid rpc chunk metadata")
	ErrChunkData        = errors.New("shimwire: invalid rpc chunk data")
	ErrChunkSequence    = errors.New("shimwire: invalid rpc chunk sequence")
	ErrChunkPayload     = errors.New("shimwire: reassembled rpc chunk payload is not a frame")
	ErrFrameFitsOneLine = errors.New("shimwire: frame fits one line and is never chunked")
	ErrFrameTooLarge    = errors.New("shimwire: frame exceeds the reassembly limit")
)

const maxChunkCount = MaxReassembledBytes / ChunkPayloadBytes

const maxChunkIDBytes = 128

func SplitChunks(chunkID string, frame []byte) ([]RPCChunk, error) {
	if chunkID == "" || len(chunkID) > maxChunkIDBytes {
		return nil, fmt.Errorf("%w: chunk id of %d bytes", ErrChunkMetadata, len(chunkID))
	}
	if len(frame) < MaxFrameBytes {
		return nil, fmt.Errorf("%w: %d bytes, limit %d", ErrFrameFitsOneLine, len(frame), MaxFrameBytes)
	}
	if len(frame) > MaxReassembledBytes {
		return nil, fmt.Errorf("%w: %d bytes, limit %d", ErrFrameTooLarge, len(frame), MaxReassembledBytes)
	}
	count := (len(frame) + ChunkPayloadBytes - 1) / ChunkPayloadBytes
	chunks := make([]RPCChunk, 0, count)
	for index := range count {
		end := min((index+1)*ChunkPayloadBytes, len(frame))
		chunks = append(chunks, RPCChunk{
			ChunkID:    chunkID,
			Index:      index,
			Count:      count,
			ByteLength: len(frame),
			Data:       base64.StdEncoding.EncodeToString(frame[index*ChunkPayloadBytes : end]),
		})
	}
	return chunks, nil
}

type Reassembler struct {
	active     bool
	chunkID    string
	count      int
	byteLength int
	nextIndex  int
	payload    []byte
	skipping   string
}

func (r *Reassembler) Push(chunk RPCChunk) ([]byte, error) {
	if r.skipping != "" {
		if chunk.ChunkID == r.skipping && chunk.Index != 0 {
			return nil, nil
		}
		r.skipping = ""
	}
	if err := chunk.validate(); err != nil {
		r.breakSequence(chunk.ChunkID)
		return nil, err
	}
	payload, err := decodeChunkData(chunk.Data)
	if err != nil {
		r.breakSequence(chunk.ChunkID)
		return nil, err
	}
	var abandoned error
	if chunk.Index == 0 {
		abandoned = r.Interrupt()
	}
	if !r.active {
		if chunk.Index != 0 {
			return nil, fmt.Errorf("%w: %s", ErrChunkSequence, r.skip(chunk))
		}
		r.active = true
		r.chunkID, r.count, r.byteLength, r.nextIndex = chunk.ChunkID, chunk.Count, chunk.ByteLength, 0
		r.payload = r.payload[:0]
	}
	if r.chunkID != chunk.ChunkID {
		abandoned := r.Interrupt()
		return nil, fmt.Errorf("%w, and %s", abandoned, r.skip(chunk))
	}
	if r.count != chunk.Count || r.byteLength != chunk.ByteLength || r.nextIndex != chunk.Index {
		r.breakSequence(chunk.ChunkID)
		return nil, fmt.Errorf(
			"%w: expected chunk %d of %q (%d chunks, %d bytes), got chunk %d of %q (%d chunks, %d bytes)",
			ErrChunkSequence, r.nextIndex, r.chunkID, r.count, r.byteLength,
			chunk.Index, chunk.ChunkID, chunk.Count, chunk.ByteLength,
		)
	}
	r.payload = append(r.payload, payload...)
	r.nextIndex++
	if len(r.payload) > r.byteLength {
		declared := r.byteLength
		r.breakSequence(chunk.ChunkID)
		return nil, fmt.Errorf("%w: more bytes than the declared %d", ErrChunkSequence, declared)
	}
	if r.nextIndex < r.count {
		return nil, abandoned
	}
	if len(r.payload) != r.byteLength {
		got, declared := len(r.payload), r.byteLength
		r.drop()
		return nil, fmt.Errorf("%w: %d bytes for a declared %d", ErrChunkSequence, got, declared)
	}
	frame := r.payload
	r.active = false
	r.payload = nil
	if err := validReassembled(frame); err != nil {
		return nil, err
	}
	return frame, nil
}

func (r *Reassembler) Building() bool {
	return r.active
}

func (r *Reassembler) Interrupt() error {
	r.skipping = ""
	if !r.active {
		return nil
	}
	chunkID, index, count := r.chunkID, r.nextIndex, r.count
	r.drop()
	return fmt.Errorf(
		"%w: %q abandoned after %d of %d chunks", ErrChunkSequence, chunkID, index, count,
	)
}

func (r *Reassembler) skip(chunk RPCChunk) string {
	r.skipping = chunk.ChunkID
	return fmt.Sprintf("%q dropped: its start was not on this stream (chunk %d of %d came first)", chunk.ChunkID, chunk.Index, chunk.Count)
}

func (r *Reassembler) breakSequence(chunkID string) {
	if r.active && chunkID == r.chunkID {
		r.skipping = chunkID
	}
	r.drop()
}

func (r *Reassembler) drop() {
	r.active = false
	r.payload = r.payload[:0]
}

func (c RPCChunk) validate() error {
	switch {
	case c.ChunkID == "" || len(c.ChunkID) > maxChunkIDBytes:
		return fmt.Errorf("%w: chunk id of %d bytes", ErrChunkMetadata, len(c.ChunkID))
	case c.Count < 2 || c.Count > maxChunkCount:
		return fmt.Errorf("%w: a sequence of %d chunks", ErrChunkMetadata, c.Count)
	case c.Index < 0 || c.Index >= c.Count:
		return fmt.Errorf("%w: chunk %d of %d", ErrChunkMetadata, c.Index, c.Count)
	case c.ByteLength < MaxFrameBytes || c.ByteLength > MaxReassembledBytes:
		return fmt.Errorf("%w: a declared length of %d bytes", ErrChunkMetadata, c.ByteLength)
	}
	return nil
}

func decodeChunkData(data string) ([]byte, error) {
	if data == "" {
		return nil, fmt.Errorf("%w: empty payload", ErrChunkData)
	}
	payload, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrChunkData, err)
	}
	if len(payload) > ChunkPayloadBytes {
		return nil, fmt.Errorf(
			"%w: %d bytes, limit %d", ErrChunkData, len(payload), ChunkPayloadBytes,
		)
	}
	return payload, nil
}

func validReassembled(frame []byte) error {
	if !utf8.Valid(frame) {
		return fmt.Errorf("%w: not valid utf-8", ErrChunkPayload)
	}
	if !json.Valid(frame) {
		return fmt.Errorf("%w: not valid json", ErrChunkPayload)
	}
	if trimmed := bytes.TrimLeft(frame, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: not a json object", ErrChunkPayload)
	}
	return nil
}
