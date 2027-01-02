package supervise

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type cleanupReservedAfterFirstCheckStore struct {
	*memStore
	answered int
}

func (s *cleanupReservedAfterFirstCheckStore) CheckLaunch(ctx context.Context, c Claim) error {
	s.answered++
	if s.answered > 1 {
		return treelifecycle.ErrCleanupReserved
	}
	return s.memStore.CheckLaunch(ctx, c)
}

func (h *harness) taskTheAgentTook() string {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7})
	p := h.pending()
	if p.DeliveredAt.IsZero() {
		h.t.Fatalf("the task is %+v, want it prompted and acknowledged: a task the daemon held back is settled by the turn that ends", p)
	}
	return p.ID
}

func (h *harness) turnEndsWithItsResultToCome(sent string) {
	h.t.Helper()
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent})
	h.wantState(StateWorking)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if p := h.pending(); p.ID != sent || p.ConfirmedAt.IsZero() {
		h.t.Fatalf("the task after the turn ended is %+v, want %s still confirmed: the prompt's result decides whose turn that was", p, sent)
	}
}

type pauseOnLaunchWriteStore struct {
	*memStore
	token   claim.Token
	pause   *pauseFlag
	pauseID int64
	armed   bool
}

func (s *pauseOnLaunchWriteStore) PutClaim(ctx context.Context, c Claim) (bool, error) {
	over, err := s.memStore.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	if s.armed && c.Token == s.token && c.State == StateLaunching {
		s.armed = false
		s.pause.set(s.pauseID)
	}
	return over, nil
}
