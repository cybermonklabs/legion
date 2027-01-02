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

func (h *harness) turnEndsWithItsResultToCome(sent string) {
	h.t.Helper()
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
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
