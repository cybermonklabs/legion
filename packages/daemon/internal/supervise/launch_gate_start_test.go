package supervise

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// An issue that leaves the workflow while the runtime provisions its claim's start, after the
// launch was written and its spec built, starts nothing: the launch gate reads the claim and its
// issue right before the runtime starts the process, after provisioning, for a spawn and for a
// resume alike. The control rows are the same launches over an issue that stays in the workflow,
// which start once.
//
// The negative control is the gate read before the runtime is asked to start, under which each
// launch over the issue moved to backlog starts a process.
func TestAnIssueThatLeavesTheWorkflowWhileItsStartIsProvisionedStartsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		claim  Claim
		leave  bool
		starts int
	}{
		{"a spawn whose issue moves to backlog while its pod is provisioned", queuedClaim(), true, 0},
		{"a resume whose issue moves to backlog while its pod is provisioned", byIDClaim(StateQueued, 3), true, 0},
		{"the control: a spawn whose issue stays in the workflow", queuedClaim(), false, 1},
		{"the control: a resume whose issue stays in the workflow", byIDClaim(StateQueued, 3), false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holds := true
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			h.store.setIssueStatus(tc.claim.Issue, "in_progress")
			provisioned := func(context.Context) error {
				if tc.leave {
					h.store.setIssueStatus(tc.claim.Issue, "backlog")
				}
				return nil
			}
			h.rt.OnSpawn, h.rt.OnResume = provisioned, provisioned
			if _, err := h.store.PutClaim(h.ctx, tc.claim); err != nil {
				t.Fatal(err)
			}
			h.start(tc.claim)

			_ = h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(7)})
			h.wantStarts(testToken, tc.starts)
			if got := h.claim(); tc.starts == 0 && (got.State != StateQueued || got.Locator != nil) {
				t.Fatalf("after the launch over the issue that left the workflow while its pod was provisioned the claim is %s with process %+v, want it queued with none",
					got.State, got.Locator)
			}
		})
	}
}

type countedTries struct {
	*memStore
	mu    sync.Mutex
	reads int
}

func (s *countedTries) AdmitTry(ctx context.Context, token claim.Token) (TryFacts, error) {
	s.mu.Lock()
	s.reads++
	s.mu.Unlock()
	return s.memStore.AdmitTry(ctx, token)
}

func (s *countedTries) tries() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// A start that falls back from its first way of resuming the claim's session to another within
// the same try reads the stored claim once: a launcher older than the lookup by id refuses the
// resume before the gate reads, and a session the launcher answers gone after the gate admitted
// the start is started fresh on that admission.
//
// The negative control is the gate read before each runtime call, under which each try reads the
// claim twice.
func TestAStartThatFallsBackWithinOneTryReadsItsClaimOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tune  func(h *harness)
		calls string
	}{
		{"a launcher that cannot look the session up by its id, resumed by the agent's own lookup", olderLauncher, "Resume Resume"},
		{"a session the launcher answers gone, started fresh", func(h *harness) { h.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()}) }, "Resume Spawn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			store := &countedTries{memStore: h.store}
			h.deps.Store = store
			tc.tune(h)
			c := byIDClaim(StateQueued, 3)
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)

			h.must(RequestSpawn{Claim: testToken, From: AutomaticLaunch()})
			var calls []string
			for _, method := range h.rt.Methods() {
				if method == "Spawn" || method == "Resume" {
					calls = append(calls, method)
				}
			}
			if got := strings.Join(calls, " "); got != tc.calls {
				t.Fatalf("setup: the try asked the runtime for %q, want %q", got, tc.calls)
			}
			if got := h.claim(); got.Locator == nil {
				t.Fatalf("setup: after the try the claim is %s with no process, want it launched", got.State)
			}
			if n := store.tries(); n != 1 {
				t.Fatalf("the try read the stored claim %d times, want once", n)
			}
		})
	}
}
