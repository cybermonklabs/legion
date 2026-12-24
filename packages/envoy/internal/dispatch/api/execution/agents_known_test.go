package execution

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The longest id the route answers for is the longest a dispatch://agent/<session id> reference
// in text names: at it the text is a reference to that session, and one byte past it is none.
func TestKnownSessionsLongestIDIsTheLongestAReferenceNames(t *testing.T) {
	t.Parallel()
	const server = "https://dispatch.test"
	longest := strings.Repeat("s", KnownSessionIDMax)
	got := text.Extract("dispatch://agent/"+longest, text.NewOrigins(server))
	if len(got) != 1 || got[0].Kind != "session" || got[0].ID != longest {
		t.Fatalf("the reference to a session id of %d bytes cites %.200v, want that session", len(longest), got)
	}
	if got := text.Extract("dispatch://agent/"+longest+"s", text.NewOrigins(server)); len(got) != 0 {
		t.Fatalf("the reference to a session id of %d bytes cites %.200v, want nothing", len(longest)+1, got)
	}
}
