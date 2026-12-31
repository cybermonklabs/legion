package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func (w *workflowRuntime) launchStarted(c supervise.Claim) bool {
	if c.Role == claim.RoleController || c.Issue == "" {
		return false
	}
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	fact := intake.ClaimLaunched{Issue: c.Issue, Claim: c.Token, Generation: c.Generation, Profile: c.LaunchProfile}
	f := launchFact(fact, c.Role)
	if w.heldBack(f) {
		return false
	}
	err := w.applyLive(ctx, f, func(ctx context.Context) error { return w.applyLaunch(ctx, fact) })
	return w.settleLive(ctx, launchUnappliedLine, launchFactFailedAlert, f, err)
}

func launchEventID(token claim.Token, generation uint64) string {
	return fmt.Sprintf("launch-started:%s:%d", token, generation)
}

func (w *workflowRuntime) applyLaunch(ctx context.Context, fact intake.ClaimLaunched) error {
	_, err := intake.ApplyFact(ctx, w.pool, terminalSource, launchEventID(fact.Claim, fact.Generation), fact, w.handlers...)
	return err
}

func (w *workflowRuntime) replayLaunches(ctx context.Context, budget time.Duration) error {
	read, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
	facts, err := store.ReadOnly(read, w.pool, "read unapplied actual launches", func(ctx context.Context, tx pgx.Tx) ([]intake.ClaimLaunched, error) {
		launches, err := store.UnappliedLaunchesTx(ctx, tx, w.projectID, terminalSource)
		if err != nil {
			return nil, err
		}
		facts := make([]intake.ClaimLaunched, 0, len(launches))
		for _, l := range launches {
			facts = append(facts, intake.ClaimLaunched{Issue: l.Issue, Claim: l.Claim, Generation: l.Generation, Profile: l.Profile})
		}
		return facts, nil
	})
	cancel()
	if err != nil {
		return err
	}
	for _, fact := range facts {
		if w.heldBack(launchFact(fact, "")) {
			continue
		}
		applying, stop := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
		err := w.applyLaunch(applying, fact)
		ends := err != nil && replayEnds(ctx, applying, err)
		stop()
		if ends {
			return fmt.Errorf("replay actual launch %s/%d: %w", fact.Claim, fact.Generation, err)
		}
		if err != nil {
			w.factUnapplied(ctx, launchUnappliedLine, launchFactFailedAlert, launchFact(fact, ""), err)
		}
	}
	return nil
}
