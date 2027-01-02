package shimwire

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

type chunkReader struct{ chunks [][]byte }

func (c *chunkReader) Read(p []byte) (int, error) {
	for len(c.chunks) > 0 && len(c.chunks[0]) == 0 {
		c.chunks = c.chunks[1:]
	}
	if len(c.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[0])
	c.chunks[0] = c.chunks[0][n:]
	return n, nil
}

func TestALineSurvivesEveryByteOffsetSplitOfAMultiByteCharacter(t *testing.T) {
	frame := `{"type":"agent_end","note":"日本語 🙂 ünïcödé"}`
	wire := []byte(frame + "\n")
	for split := 1; split < len(wire); split++ {
		reader := NewReader(&chunkReader{chunks: [][]byte{wire[:split:split], wire[split:]}})
		line, err := reader.ReadLine()
		if err != nil {
			t.Fatalf("split at %d: ReadLine: %v", split, err)
		}
		if string(line) != frame {
			t.Fatalf("split at %d: ReadLine = %q, want %q", split, line, frame)
		}
	}
}

func TestBlankAndPaddedLinesAreTrimmedAndSkipped(t *testing.T) {
	reader := NewReader(strings.NewReader("\n  \r\n  {\"type\":\"agent_start\"}  \n\n{\"type\":\"agent_end\"}\n\n"))
	for _, want := range []string{`{"type":"agent_start"}`, `{"type":"agent_end"}`} {
		line, err := reader.ReadLine()
		if err != nil {
			t.Fatalf("ReadLine: %v", err)
		}
		if string(line) != want {
			t.Fatalf("ReadLine = %q, want %q", line, want)
		}
	}
	if _, err := reader.ReadLine(); !errors.Is(err, io.EOF) {
		t.Fatalf("ReadLine at the end = %v, want io.EOF", err)
	}
}

func TestALineLargerThanTheReadBufferArrivesWhole(t *testing.T) {
	line := []byte(`{"type":"agent_end","text":"` + strings.Repeat("x", MaxFrameBytes-64) + `"}`)
	reader := NewReader(&chunkReader{chunks: split(append(append([]byte{}, line...), '\n'), 4096)})
	got, err := reader.ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if !bytes.Equal(got, line) {
		t.Fatalf("ReadLine returned %d bytes, want the %d-byte line back", len(got), len(line))
	}
}

func TestALineOverThePlainFrameLimitIsRefusedByName(t *testing.T) {
	wire := append(bytes.Repeat([]byte("x"), MaxFrameBytes), '\n')
	reader := NewReader(&chunkReader{chunks: split(wire, 64<<10)})
	_, err := reader.ReadLine()
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("ReadLine = %v, want ErrLineTooLong", err)
	}
	if _, again := reader.ReadLine(); !errors.Is(again, ErrLineTooLong) {
		t.Fatalf("second ReadLine = %v, want the same ErrLineTooLong", again)
	}
}

func TestATrailingPartialLineIsNeverDeliveredAsAFrame(t *testing.T) {
	reader := NewReader(strings.NewReader("{\"type\":\"agent_start\"}\n{\"type\":\"agent_"))
	if _, err := reader.ReadLine(); err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if _, err := reader.ReadLine(); !errors.Is(err, io.EOF) {
		t.Fatalf("ReadLine after a partial line = %v, want io.EOF", err)
	}
}

func split(b []byte, size int) [][]byte {
	var chunks [][]byte
	for len(b) > size {
		chunks = append(chunks, b[:size:size])
		b = b[size:]
	}
	return append(chunks, b)
}
