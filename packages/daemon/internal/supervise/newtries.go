package supervise

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

// NewTriesSpent says that the launcher that runs the claim's agent program used up its new tries after
// a model error in run Generation: turn Turn failed, and the launcher does not try again by itself.
// Detail is the error of that turn. The launcher sends the end of a turn again until the daemon answers,
// so the same fact can come more than once.
type NewTriesSpent struct {
	Claim      claim.Token
	Generation uint64
	Turn       string
	Detail     string
}

func (NewTriesSpent) isEvent() {}

// newTriesSpent ends a worker whose launcher used up its new tries after a model error the way a worker
// whose prompt retirements ran out ends: exhausted, with the cause provider_error and its process stopped.
// The reconcile of its task then tells its architect, once for the launch. An architect does not run out
// while its issue runs: it keeps its process and its state, and its next message gets a new try.
func newTriesSpent(m *Machine, ctx context.Context, ev Event) error {
	spent := ev.(NewTriesSpent)
	if !m.exhausts() {
		m.log.Warn("supervise: the launcher used up its new tries after a model error on the architect; an architect does not end for it",
			"generation", spent.Generation, "turn", spent.Turn, "error", spent.Detail)
		return nil
	}
	why := "the launcher's new tries after a model error ran out"
	if spent.Detail != "" {
		why += ": " + spent.Detail
	}
	why = storetext.FarSideError(why)
	task, err := m.taskProcessHeld(ctx)
	if err != nil {
		return err
	}
	if !task {
		return m.exhaust(ctx, CauseProviderError, why)
	}
	if err := m.endTaskProcessForRecovery(ctx, endFailed(why)); err != nil {
		return fmt.Errorf("end the task process of %s after its launcher's new tries ran out: %w", m.claim.Token, err)
	}
	return m.persistEndedClaim(ctx, StateExhausted, CauseProviderError, why)
}
