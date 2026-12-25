package shimwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var ErrEmbeddedNewline = errors.New("shimwire: a frame line may not contain a newline")

type Writer struct {
	slot chan struct{}
	dst  io.Writer
	buf  bytes.Buffer
	json *json.Encoder
}

type ContextWriter interface {
	WriteContext(ctx context.Context, p []byte) (int, error)
}

func NewWriter(dst io.Writer) *Writer {
	w := &Writer{slot: make(chan struct{}, 1), dst: dst}
	w.json = newFrameEncoder(&w.buf)
	return w
}

func newFrameEncoder(dst io.Writer) *json.Encoder {
	encoder := json.NewEncoder(dst)
	encoder.SetEscapeHTML(false)
	return encoder
}

func FrameLen(f Frame) (int, error) {
	var line byteCount
	if err := newFrameEncoder(&line).Encode(f); err != nil {
		return 0, fmt.Errorf("encode the %s frame: %w", f.FrameType(), err)
	}
	return int(line), nil
}

type byteCount int

func (c *byteCount) Write(p []byte) (int, error) {
	*c += byteCount(len(p))
	return len(p), nil
}

func (w *Writer) WriteFrame(f Frame) error {
	return w.WriteFrameContext(context.Background(), f)
}

func (w *Writer) WriteFrameContext(ctx context.Context, f Frame) error {
	return w.writeFrame(ctx, "", f)
}

func (w *Writer) WriteChunkableFrame(ctx context.Context, chunkID string, f Frame) error {
	return w.writeFrame(ctx, chunkID, f)
}

func (w *Writer) writeFrame(ctx context.Context, chunkID string, f Frame) error {
	if err := w.take(ctx); err != nil {
		return fmt.Errorf("the %s frame waited for the writer: %w", f.FrameType(), err)
	}
	defer w.release()
	w.buf.Reset()
	if err := w.json.Encode(f); err != nil {
		return fmt.Errorf("encode the %s frame: %w", f.FrameType(), err)
	}
	if chunkID != "" && w.buf.Len() > MaxFrameBytes {
		chunks, err := SplitChunks(chunkID, w.buf.Bytes()[:w.buf.Len()-1])
		w.buf = bytes.Buffer{}
		if err != nil {
			return err
		}
		for _, chunk := range chunks {
			w.buf.Reset()
			if err := w.json.Encode(chunk); err != nil {
				return err
			}
			if err := w.writeHeld(ctx); err != nil {
				return err
			}
		}
		return nil
	}
	return w.writeHeld(ctx)
}

func (w *Writer) WriteLine(line []byte) error {
	w.slot <- struct{}{}
	defer w.release()
	w.buf.Reset()
	w.buf.Write(line)
	w.buf.WriteByte('\n')
	return w.writeHeld(context.Background())
}

func (w *Writer) take(ctx context.Context) error {
	if ctx.Err() == nil {
		select {
		case w.slot <- struct{}{}:
			return nil
		case <-ctx.Done():
		}
	}
	return context.Cause(ctx)
}

func (w *Writer) release() { <-w.slot }

func (w *Writer) writeHeld(ctx context.Context) error {
	line := w.buf.Bytes()
	if i := bytes.IndexByte(line[:len(line)-1], '\n'); i >= 0 {
		return fmt.Errorf("%w (at byte %d of %d)", ErrEmbeddedNewline, i, len(line)-1)
	}
	if len(line) > MaxFrameBytes {
		return fmt.Errorf("%w: %d bytes, limit %d", ErrLineTooLong, len(line), MaxFrameBytes)
	}
	if dst, ok := w.dst.(ContextWriter); ok {
		_, err := dst.WriteContext(ctx, line)
		return err
	}
	_, err := w.dst.Write(line)
	return err
}
