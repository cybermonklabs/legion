package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var (
	errLastTryUnwired   = errors.New("this daemon decides no claim of an agent that the launcher runs yet")
	errClaimsUnrestored = errors.New("this daemon has not restored its claims yet")
)

// decidesClaims gives the runs the way to hand a claim's machine an event and wait for its decision.
func (t *taskwayRuns) decidesClaims(decide func(ctx context.Context, token claim.Token, ev supervise.Event) error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.decideClaim = decide
}

// lastTry hands the claim's machine the end of a failed turn after which the launcher tries no more,
// and returns once the machine has decided it: a worker ends for it, and an architect does not. It runs
// for each copy of that end, also one the store holds already, because the launcher sends the end
// again until its answer carries no error, and the machine takes the same end twice as it takes it once.
func (t *taskwayRuns) lastTry(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded) error {
	if !ended.End.LastTry {
		return nil
	}
	t.mu.RLock()
	decide := t.decideClaim
	t.mu.RUnlock()
	if decide == nil {
		return fmt.Errorf("%w: the last try in turn %s of %s", errLastTryUnwired, ended.End.Turn, token)
	}
	detail := ""
	if failure := ended.End.Error; failure != nil {
		detail = cmp.Or(failure.Message, failure.Code)
	}
	spent := supervise.NewTriesSpent{Claim: token, Generation: ended.Generation, Turn: ended.End.Turn, Detail: detail}
	if err := decide(ctx, token, spent); err != nil {
		return fmt.Errorf("decide the last try in turn %s of %s: %w", ended.End.Turn, token, err)
	}
	return nil
}

// decideNow hands the machine of a claim an event and waits for its decision. Before the daemon has
// restored its claims it decides nothing and says so, and the caller asks again. A caller that goes
// away does not cut the decision short; the daemon's stop does. A claim the store does not hold has
// nothing to decide.
func (s *supervisor) decideNow(ctx context.Context, token claim.Token, ev supervise.Event) error {
	select {
	case <-s.restored:
	default:
		return errClaimsUnrestored
	}
	deciding, cancel := context.WithCancel(pg.Worker(context.WithoutCancel(ctx), pg.ClassSupervise))
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	m, release, found, err := s.MachineOf(deciding, token)
	if err != nil || !found {
		return err
	}
	defer release()
	return m.Handle(deciding, ev)
}
