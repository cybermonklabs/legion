package shimwire

import (
	"bytes"
	"errors"
	"testing"
)

type shortMetricWriter struct{}
func (shortMetricWriter) Write([]byte) (int, error) { return 3, errors.New("interrupted") }

func TestWriterObservesActualBytesAndFrameClass(t *testing.T) {
	t.Parallel()
	var dst bytes.Buffer
	w := NewWriter(&dst)
	var class string
	var count int
	w.Observe = func(c string, n int) { class, count = c, n }
	if err := w.WriteFrame(HelloAck{}); err != nil { t.Fatal(err) }
	if class != TypeHelloAck || count != len("{\"type\":\"hello_ack\"}\n") { t.Fatalf("observation = %q %d", class, count) }
	if err := w.WriteLine([]byte(`{"type":"unknown"}`)); err != nil { t.Fatal(err) }
	if class != "raw" || count != len("{\"type\":\"unknown\"}\n") { t.Fatalf("raw observation = %q %d", class, count) }
	partial := NewWriter(shortMetricWriter{})
	partial.Observe = w.Observe
	if err := partial.WriteFrame(HelloAck{}); err == nil { t.Fatal("short write succeeded") }
	if class != TypeHelloAck || count != 3 { t.Fatalf("partial observation = %q %d", class, count) }
}
