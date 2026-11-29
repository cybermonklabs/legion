package supervise

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The background hold names the holder and alerts the architect once at the limit.
// A long wait must not authorize adoption while the same work is still running.
func TestAStalledBackgroundAdoptionHoldTellsTheArchitectAndDoesNotAdopt(t *testing.T) {
	h := newHarnessOf(t, testerClaim())
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "tester", Email: "tester@example.com"}, nil
	}
	running := true
	h.deps.IssueBackgroundWork = func(context.Context, string) (claim.Token, []string, bool, error) {
		return testToken, []string{"subagent"}, running, nil
	}
	var notices []AdoptionBackgroundStall
	const limit = 4 * time.Hour
	h.deps.AdoptionBackgroundLimit = limit
	h.deps.AdoptionBackgroundStalled = func(_ context.Context, waiting Claim, stall AdoptionBackgroundStall) error {
		if waiting.Token != testerToken {
			t.Errorf("waiting claim = %q, want %q", waiting.Token, testerToken)
		}
		notices = append(notices, stall)
		return nil
	}
	h.restart()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testerToken, ID: "outbox:1", Phase: phase.Testing, Generation: 5, Task: "test the branch"})
	h.advance(limit - time.Second)
	h.observe(runtime.Alive)
	if len(notices) != 0 {
		t.Fatalf("notices before the limit = %+v, want none", notices)
	}
	h.advance(time.Second)
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)
	if len(notices) != 1 || notices[0].Holder != testToken || notices[0].DeliveryID != "outbox:1" || notices[0].HeldFor != limit {
		t.Fatalf("notices at the limit = %+v, want one for %s and outbox:1 after %v", notices, testToken, limit)
	}
	if lines := h.logs.lines("phase task waits rather than adopt the working copy", "background="+string(testToken)); len(lines) != 1 {
		t.Fatalf("background hold logged %d times, want once", len(lines))
	}
	h.wantCalls("AdoptWorkingCopy", 0)
	running = false
	h.observe(runtime.Alive)
	h.wantCalls("AdoptWorkingCopy", 1)
}
