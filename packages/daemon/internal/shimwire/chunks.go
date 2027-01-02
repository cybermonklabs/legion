package shimwire

import (
	"encoding/base64"
	"errors"
	"fmt"
)

var (
	ErrChunkMetadata    = errors.New("shimwire: invalid rpc chunk metadata")
	ErrFrameFitsOneLine = errors.New("shimwire: frame fits one line and is never chunked")
	ErrFrameTooLarge    = errors.New("shimwire: frame exceeds the reassembly limit")
)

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
