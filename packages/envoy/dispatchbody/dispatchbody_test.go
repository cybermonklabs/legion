package dispatchbody

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A client normalizes text as Dispatch does before it builds a tree around the text's lines.
func TestLineFeedsWritesLineEndingsAsDispatchDoes(t *testing.T) {
	for _, text := range []string{"", "plain", "a\r\nb", "a\rb", "a\r\r\nb\n", "\r", "\r\n", "x\n\ry"} {
		if got, want := LineFeeds(text), pmdoc.LineFeeds(text); got != want {
			t.Errorf("LineFeeds(%q) = %q, want Dispatch's %q", text, got, want)
		}
	}
}
