package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// launchStarted records a process that Runtime.Spawn/Resume actually started. It runs inside the
// machine's decision, before the locator write and before registration or ready can be handled.
// The fact inserts the immutable launch row and splits any changed-profile step run together.
// A failed fact stops the workflow, as a failed terminal fact does; boot replays recorded launches.
func (w *workflowRuntime) launchStarted(c supervise.Claim) bool {
	if c.Role == claim.RoleController || c.Issue == "" {
		return false
	}
	ctx := store.ForConcurrentWorker(context.Background())
	if err := w.applyLaunch(ctx, intake.ClaimLaunched{Issue: c.Issue, Claim: c.Token, Generation: c.Generation, Profile: c.LaunchProfile}); err != nil {
		w.log.Error("apply actual launch fact", "claim", c.Token, "generation", c.Generation, "error", err)
		select {
		case w.failed <- err:
		default:
		}
		return false
	}
	return true
}

func launchEventID(token claim.Token, generation uint64) string {
	return fmt.Sprintf("launch-started:%s:%d", token, generation)
}

func (w *workflowRuntime) applyLaunch(ctx context.Context, fact intake.ClaimLaunched) error {
	_, err := intake.ApplyFact(ctx, w.pool, terminalSource, launchEventID(fact.Claim, fact.Generation), fact, w.handlers...)
	return err
}

// replayLaunches recovers a stop between a launch row's first insert and its process-start fact.
// Final totals or the locator write can insert that row first. Read only this project's rows with
// no applied launch fact, in generation order, and use each row's own profile, including unknown.
// Replaying an old launch cannot split a later run: its start generation fences splitAtProfile.
func (w *workflowRuntime) replayLaunches(ctx context.Context, project string, budget time.Duration) error {
	read, cancel := store.BoundAfterAcquire(ctx, replayAcquire, budget)
	rows, err := w.pool.Query(read, `select c.issue, l.claim, l.generation, coalesce(l.role_profile, '')
		from claim_launches l join claims c on c.token = l.claim
		where c.project = $1 and c.role <> 'controller' and not exists (
			select 1 from processed_events p where p.source = $2
			and p.event_id = 'launch-started:' || l.claim || ':' || l.generation::text)
		order by l.claim, l.generation`, project, terminalSource)
	if err != nil {
		cancel()
		return fmt.Errorf("read unapplied actual launches: %w", err)
	}
	var facts []intake.ClaimLaunched
	for rows.Next() {
		var fact intake.ClaimLaunched
		var generation int64
		if err := rows.Scan(&fact.Issue, &fact.Claim, &generation, &fact.Profile); err != nil {
			rows.Close()
			cancel()
			return err
		}
		fact.Generation = uint64(generation)
		facts = append(facts, fact)
	}
	err = rows.Err()
	rows.Close()
	cancel()
	if err != nil {
		return err
	}
	for _, fact := range facts {
		applying, stop := store.BoundAfterAcquire(ctx, replayAcquire, budget)
		err := w.applyLaunch(applying, fact)
		stop()
		if err != nil {
			return fmt.Errorf("replay actual launch %s/%d: %w", fact.Claim, fact.Generation, err)
		}
	}
	return nil
}
