package genbytealg

import (
	"strings"
	"testing"
)

func TestBytesOverlayRefusesAnUnknownAllocationProducer(t *testing.T) {
	t.Parallel()
	for _, change := range []struct{ from, to string }{
		{"append([]byte(nil), make([]byte, c)...)", "make([]byte, c)"},
		{"i := copy(b2, b)", "i := copy(b2, b[:len(b)-1])"},
		{"c = 2 * cap(b)", "c = 3 * cap(b)"},
	} {
		t.Run(change.to, func(t *testing.T) {
			root := fakeRoot(t, goroot(t), nil, "bytes", "buffer.go", func(src string) string {
				if !strings.Contains(src, change.from) {
					t.Fatalf("allocation producer has no %q", change.from)
				}
				return strings.Replace(src, change.from, change.to, 1)
			})
			if _, err := bytesOverlay(root); err == nil {
				t.Fatal("bytesOverlay accepted an unknown allocation producer")
			}
		})
	}
}
