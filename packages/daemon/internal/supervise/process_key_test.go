package supervise

import (
	"testing"
)

// The daemon takes a request by the key of the agent's process, so a key names nobody once that process
// is replaced. No secrets broker takes the key here.
func TestTheKeyOfAnAgentsProcessEndsWithIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	if key := h.m.ProcessKey(); key != "" {
		t.Fatalf("a process that said nothing yet has the key %q, want none", key)
	}
	h.helloWithIdentity()
	if key := h.m.ProcessKey(); key != testIdentity.Thumbprint {
		t.Fatalf("the process has the key %q, want %q, which its hello named", key, testIdentity.Thumbprint)
	}
	h.register()
	h.ready()
	h.dies()
	h.wantState(StateLaunching)
	if key := h.m.ProcessKey(); key != "" {
		t.Fatalf("the next process has the key %q before its hello, want none", key)
	}
}
