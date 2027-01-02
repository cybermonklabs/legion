package supervise

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// NewTriesSpent says that the launcher that runs the claim's agent program does not try again by itself
// after a model error in run Generation: turn Turn failed, and either it used up the new tries or
// CannotClear says that no new try clears its error. Detail is that error. An error that cannot clear
// fails the claim of each role. New tries that ran out end a worker as exhausted, and an architect keeps
// its process and its state, so its next message gets a new try. The launcher sends the end of a turn
// again until the daemon answers, so the same fact can come more than once.
type NewTriesSpent struct {
	Claim       claim.Token
	Generation  uint64
	Turn        string
	Detail      string
	CannotClear bool
}

func (NewTriesSpent) isEvent() {}

func newTriesSpent(m *Machine, ctx context.Context, ev Event) error {
	spent := ev.(NewTriesSpent)
	state, why := StateExhausted, "the launcher's new tries after a model error ran out"
	if spent.CannotClear {
		state, why = StateFailed, "a provider error that cannot clear ended a turn of this claim's agent"
	} else if !m.exhausts() {
		m.log.Warn("supervise: the launcher used up its new tries after a model error on the architect; an architect does not end for it",
			"generation", spent.Generation, "turn", spent.Turn, "error", spent.Detail)
		return nil
	}
	if spent.Detail != "" {
		why += ": " + spent.Detail
	}
	why = storetext.FarSideError(why)
	task, err := m.taskProcessHeld(ctx)
	if err != nil {
		return err
	}
	if !task {
		return m.endClaim(ctx, state, CauseProviderError, why)
	}
	if err := m.endTaskProcessForRecovery(ctx, endFailed(why)); err != nil {
		return fmt.Errorf("end the task process of %s after the last try of its launcher: %w", m.claim.Token, err)
	}
	return m.persistEndedClaim(ctx, state, CauseProviderError, why)
}
