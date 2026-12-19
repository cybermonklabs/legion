package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// launchStarted records a process that Runtime.Spawn/Resume actually started. It runs inside the
// machine's decision, before the locator write and before registration or ready can be handled.
// The fact inserts the immutable launch row and splits any changed-profile step run together.
// A failure the store may clear is tried again until it lands or the daemon stops (applyLive). A
// launch of a claim with a fact left unapplied this boot is held back (heldBack), and what is left
// is sorted as fact_unapplied.go says (settleLive): the store's stops the daemon, and the fact's
// own is left unapplied. Each answers that the launch row is not durable.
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

// applyLaunch applies an actual launch's fact. The fact can end the step the claim's last launch
// ran in (workflow's splitAtProfile), and it waits for no write of that launch's final totals: an
// end that finds them not yet kept keeps a late count, which the write counts once it lands
// (supervision.countLateFinal).
func (w *workflowRuntime) applyLaunch(ctx context.Context, fact intake.ClaimLaunched) error {
	_, err := intake.ApplyFact(ctx, w.pool, terminalSource, launchEventID(fact.Claim, fact.Generation), fact, w.handlers...)
	return err
}

// replayLaunches recovers a stop between a launch row's first insert and its process-start fact.
// Final totals or the locator write can insert that row first. Read only the rows of this daemon's
// claims, whose project is projectID (the project token the claims table holds, not the Dispatch
// project key), with no applied launch fact, in generation order, and use each row's own profile,
// including unknown. Boot runs it before it launches any claim again (supervision.start), so a
// launch row the stop left unapplied splits its run before the relaunch's own fact applies.
// Replaying an old launch cannot split a later run: its start generation fences splitAtProfile.
// A launch whose fact fails for a cause of its own is left unapplied (factUnapplied), and the
// claim's later rows, its relaunch's live fact and its ready or failure are held back for the boot
// (heldBack), so none applies before it; the next boot replays the rows in their order. The
// daemon's stop, a fact past its budget, or a failure that is the store's (storeFailure) ends the
// boot, as every failure did before.
func (w *workflowRuntime) replayLaunches(ctx context.Context, budget time.Duration) error {
	read, cancel := pg.BoundAfterAcquire(ctx, replayAcquire, budget)
	facts, err := store.ReadOnly(read, w.pool, "read unapplied actual launches", func(ctx context.Context, tx pgx.Tx) ([]intake.ClaimLaunched, error) {
		rows, err := tx.Query(ctx, `select c.issue, l.claim, l.generation, coalesce(l.role_profile, '')
			from claim_launches l join claims c on c.token = l.claim
			where c.project = $1 and c.role <> 'controller' and not exists (
				select 1 from processed_events p where p.source = $2
				and p.event_id = 'launch-started:' || l.claim || ':' || l.generation::text)
			order by l.claim, l.generation`, w.projectID, terminalSource)
		if err != nil {
			return nil, fmt.Errorf("read unapplied actual launches: %w", err)
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (intake.ClaimLaunched, error) {
			var fact intake.ClaimLaunched
			var generation int64
			err := row.Scan(&fact.Issue, &fact.Claim, &generation, &fact.Profile)
			fact.Generation = uint64(generation)
			return fact, err
		})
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
