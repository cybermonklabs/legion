package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func wakeRuntime(t *testing.T) (*workflowRuntime, *store.Pool, *bytes.Buffer) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	st := outboxTreeStore(t, pool, "LEGION-208")
	logged := &bytes.Buffer{}
	w := &workflowRuntime{pool: pool, projectID: "legion", idleStore: st,
		log: slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	return w, pool, logged
}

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

	testwait.Eventually(t, "the workflow facts of the claim's ready and its failure", func() bool {
		return len(facts.applied()) >= 2
	})
	if got := facts.applied(); len(got) != 2 || got[0] != "ready" || got[1] != "failed" {
		t.Fatalf("workflow facts = %v, want the claim's ready and its failure", got)
	}
}
