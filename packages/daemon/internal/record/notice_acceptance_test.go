package record

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"
)

func TestNewNoticeChecksRenderedSourceBeforeCanonicalRawBytes(t *testing.T) {
	t.Parallel()
	if err := CheckNewNotice("a reason", "legion-daemon:LEGION"); err != nil {
		t.Fatalf("ordinary reason: %v", err)
	}
	if err := CheckNewNotice(strings.Repeat("dispatch://role/a ", 1760), "legion-daemon:LEGION"); err == nil {
		t.Fatal("new reason passed despite its rendered source block exceeding the bound")
	}
	body := strings.Repeat(strings.Repeat("&", 30000)+"\n\n", 7)
	if err := dispatchbody.Check(LongestPost(body)); err != nil {
		t.Fatalf("canonical-byte fixture exceeds a rendered source bound: %v", err)
	}
	if err := CheckNewNotice(body, "legion-daemon:LEGION"); err == nil {
		t.Fatal("new reason passed despite its canonical HTML-escaped request exceeding one MiB")
	}
}
