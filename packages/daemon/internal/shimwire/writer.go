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
	_, err := w.writeFrame(ctx, f)
	return err
}

// WriteFrameStatus reports whether the underlying writer wrote the whole frame,
// including its final newline. A complete write can still return an error.
func (w *Writer) WriteFrameStatus(f Frame) (complete bool, err error) {
	return w.writeFrame(context.Background(), f)
}

// WriteFrameStatusContext bounds waiting for the writer and any contextual sink.
// A complete newline-terminated frame may still be accompanied by an error.
func (w *Writer) WriteFrameStatusContext(ctx context.Context, f Frame) (bool, error) {
	return w.writeFrame(ctx, f)
}

func (w *Writer) writeFrame(ctx context.Context, f Frame) (bool, error) {
	if err := w.take(ctx); err != nil {
		return false, fmt.Errorf("the %s frame waited for the writer: %w", f.FrameType(), err)
	}
	defer w.release()
	w.buf.Reset()
	if err := w.encode(f); err != nil {
		return false, fmt.Errorf("encode the %s frame: %w", f.FrameType(), err)
	}
	return w.writeHeld(ctx)
}

func (w *Writer) encode(f Frame) error {
	own, ok := f.(interface{ line() ([]byte, error) })
	if !ok {
		return w.json.Encode(f)
	}
	line, err := own.line()
	if err != nil {
		return err
	}
	w.buf.Write(line)
	return w.buf.WriteByte('\n')
}

func (w *Writer) WriteLine(line []byte) error {
	w.slot <- struct{}{}
	defer w.release()
	w.buf.Reset()
	w.buf.Write(line)
	w.buf.WriteByte('\n')
	_, err := w.writeHeld(context.Background())
	return err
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

func (w *Writer) writeHeld(ctx context.Context) (bool, error) {
	line := w.buf.Bytes()
	if i := bytes.IndexByte(line[:len(line)-1], '\n'); i >= 0 {
		return false, fmt.Errorf("%w (at byte %d of %d)", ErrEmbeddedNewline, i, len(line)-1)
	}
	if len(line) > MaxFrameBytes {
		return false, fmt.Errorf("%w: %d bytes, limit %d", ErrLineTooLong, len(line), MaxFrameBytes)
	}
	var n int
	var err error
	if dst, ok := w.dst.(ContextWriter); ok {
		n, err = dst.WriteContext(ctx, line)
	} else {
		n, err = w.dst.Write(line)
	}
	if n >= len(line) {
		return true, err
	}
	if err == nil {
		err = io.ErrShortWrite
	}
	return false, err
}
