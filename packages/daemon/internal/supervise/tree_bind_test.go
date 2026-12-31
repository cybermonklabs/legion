package supervise

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// unboundTaskHarness is a task claim its tree's lifecycle never bound (TreeEpoch 0, as for a task-only process),
// ready and at the last turn wait before its prompt retirement. The claim is an exact task claim only from Ready
// on, so that its first launch is the harness's own.
func unboundTaskHarness(t *testing.T) (*harness, *refusingStore) {
	t.Helper()
	var exact atomic.Bool
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
			return exact.Load() && token == testToken, nil
		}
	})
	h.reach(StateReady)
	exact.Store(true)
	if c := h.claim(); c.TreeEpoch != 0 || !c.unboundToTree() {
		t.Fatalf("premise: the claim is bound to epoch %d of its tree, want no binding", c.TreeEpoch)
	}
	h.must(RequestDeliver{Claim: h.token, Task: "the task"})
	for range testLimits().PromptFailures - 1 {
		h.advance(testRPC)
		h.observe(runtime.Alive)
	}
	return h, s
}

// A refused admission of an unbound task claim to its tree's lifecycle (bindToTree) is a refused claim write, as
// the refused admission of an operator's retry is (revive): it is logged as one, the machine reads the claim
// again, and the retirement it was made for does not happen. The test fails while bindToTree returns the store's
// refusal as it is: nothing logs the refusal and nothing reads the claim again.
func TestARefusedTreeAdmissionOfAnUnboundTaskClaimIsARefusedClaimWrite(t *testing.T) {
	t.Parallel()
	h, s := unboundTaskHarness(t)
	s.refuseCalls("AdmitClaim")
	mark := s.mark()

	h.advance(testRPC)

	if asked := s.since(mark); !slices.Contains(asked, "AdmitClaim"+refusedCall) {
		t.Fatalf("the retirement asked the store for %v; want the refused admission of the unbound claim", asked)
	}
	refused := h.records.of(RefusedWriteLine)
	if len(refused) != 1 || refused[0].level != slog.LevelError {
		t.Fatalf("the refused admission was logged as a refused claim write %d times (%+v), want once at Error", len(refused), refused)
	}
	if store, _ := refused[0].attr("store"); store.String() != "AdmitClaim" {
		t.Errorf("the refused write's line names the store call %q, want AdmitClaim", store.String())
	}
	if got := len(h.records.of(RereadLine)); got != 1 {
		t.Errorf("the claim was read again %d times after the refused admission, want once", got)
	}
	h.wantCalls("Stop", 0)
	if c := h.claim(); c.Budgets.PromptRetires != 0 || c.Locator == nil {
		t.Errorf("after the refused admission the claim has budgets %+v and locator %+v; want no retirement and its process kept", c.Budgets, c.Locator)
	}
}

// bindToTree in the window after a refused claim write writes nothing and answers a routine wait until the window
// ends, as a spawn in the window does, so that a decision that meets it logs no error. The test fails while
// bindToTree answers that window with a plain error, which a timer's decision logs at Error.
func TestATreeAdmissionInTheWritesWindowIsARoutineWaitUntilTheWindowEnds(t *testing.T) {
	t.Parallel()
	h, s := refusingHarness(t, queuedClaim())
	mark := s.mark()
	until := h.clock.Now().Add(testProbe)

	h.m.mu.Lock()
	h.m.writesWaitUntil = until
	err := h.m.bindToTree(h.ctx)
	h.m.mu.Unlock()

	if err == nil || !wait.OnlyRoutine(err) || DecisionErrorLevel(err) == slog.LevelError {
		t.Fatalf("bindToTree in the writes window = %v; want a routine wait, which no decision logs at Error", err)
	}
	if at, ok := wait.UntilAt(err); !ok || !at.Equal(until) {
		t.Errorf("bindToTree's wait ends at %v (%t), want the window's end %v", at, ok, until)
	}
	if asked := s.since(mark); len(asked) != 0 {
		t.Errorf("bindToTree in the writes window asked the store for %v, want nothing", asked)
	}
}
