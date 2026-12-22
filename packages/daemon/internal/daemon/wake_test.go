package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// wakeRuntime is the smallest workflowRuntime a pass over the project's claims reads: the
// project, the store and a log a test can read back.
func wakeRuntime(t *testing.T) (*workflowRuntime, *store.Pool, *bytes.Buffer) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	st := outboxTreeStore(t, pool, "LEGION-208")
	logged := &bytes.Buffer{}
	w := &workflowRuntime{pool: pool, projectID: "legion", idleStore: st,
		log: slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	return w, pool, logged
}

// terminalHandler counts the workflow facts a claim's durable states applied, by their kind.
type terminalHandler struct {
	mu    sync.Mutex
	facts []string
}

func (h *terminalHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch fact.(type) {
	case intake.ClaimReady:
		h.facts = append(h.facts, "ready")
	case intake.ClaimFailed:
		h.facts = append(h.facts, "failed")
	}
	return intake.Result{}, nil
}

func (h *terminalHandler) applied() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.facts...)
}

// A supervisor keeps one durable-state callback (supervisor.OnDurableState assigns it), and the
// workflow facts a claim's ready and failure are run on it. A second registration would leave
// only the last, which dropped every ClaimReady and ClaimFailed the workflow runs on.
//
// The callback is taken from the supervisor the boot's attach installed it on, never called as a
// method: a second registration in attach would be the same defect again, and only the hook the
// supervisor ends up holding shows it.
func TestTheDaemonsDurableStateCallbackCarriesTheFacts(t *testing.T) {
	t.Parallel()
	w, _, _ := wakeRuntime(t)
	facts := &terminalHandler{}
	w.handlers = []intake.Handler{facts}
	held := supervise.Claim{Token: "legion-legion-208-implementer", Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sup := newSupervisor(ctx, w.idleStore, "legion", "LEGION", t.TempDir(), quietLogger())
	w.attach(&supervision{supervisor: sup, log: quietLogger(), refreshGate: supervise.NewRefreshGate(0)})
	hook := sup.durableState
	if hook == nil {
		t.Fatal("attach left the supervisor no durable-state callback")
	}

	hook(held, supervise.StateReady)
	hook(held, supervise.StateWorking)
	hook(held, supervise.StateFailed)

	deadline := time.Now().Add(10 * time.Second)
	for len(facts.applied()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := facts.applied(); len(got) != 2 || got[0] != "ready" || got[1] != "failed" {
		t.Fatalf("workflow facts = %v, want the claim's ready and its failure", got)
	}
}
