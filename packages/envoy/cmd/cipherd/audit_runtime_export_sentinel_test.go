//go:build multiprocess

package main

import (
	"bytes"
	"testing"
)

// The fixture's AWS-shaped value is synthetic. A bounded overlap also checks
// a token whose bytes straddle consecutive fragment writes.
type exportSentinelWriter struct {
	tail  [19]byte
	used  int
	found bool
}

func (w *exportSentinelWriter) Write(p []byte) (int, error) {
	pattern := []byte(exportAWSShape)
	if bytes.Contains(p, pattern) {
		w.found = true
	}
	var crossing [38]byte
	n := copy(crossing[:], w.tail[:w.used])
	n += copy(crossing[n:], p[:min(len(p), len(pattern)-1)])
	if bytes.Contains(crossing[:n], pattern) {
		w.found = true
	}
	if len(p) >= len(w.tail) {
		w.used = copy(w.tail[:], p[len(p)-len(w.tail):])
	} else {
		previous := w.used
		keep := min(previous, len(w.tail)-len(p))
		copy(w.tail[:keep], w.tail[previous-keep:previous])
		w.used = keep + copy(w.tail[keep:], p)
	}
	return len(p), nil
}
func TestAuditExportSentinelObservationCrossesEveryCut(t *testing.T) {
	t.Parallel()
	value := []byte(exportAWSShape)
	for split := range len(value) + 1 {
		var writer exportSentinelWriter
		_, _ = writer.Write(value[:split])
		_, _ = writer.Write(value[split:])
		if !writer.found {
			t.Fatalf("sentinel observer missed byte cut%d", split)
		}
	}
	var safe exportSentinelWriter
	_, _ = safe.Write([]byte("[redacted]"))
	if safe.found {
		t.Fatal("sentinel observer matched the redaction marker")
	}
}
