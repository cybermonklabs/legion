package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// stopForBacklog is the physical stop of an issue Dispatch backlog took out (record.BacklogStop):
// every writer of the issue stops, its sessions end and its pod is suspended, and only then is
// the stop written ended (issues.backlog_stopped) and the admission slot given back. It saves no
// workspace and writes nothing to GitHub.
//
// Every claim of the issue is asked to end (supervise.RequestEnd, which cuts a turn off), each on
// a goroutine of its own, whatever its published view says: a decision under way publishes the
// launch it makes only once it writes it, so a claim that reads queued or failed may be in a
// launch that passed its check before the move (a start's spawn, a failed claim's retry). An end
// cancels a start in flight before it takes the machine's lock and then waits for that lock; a
// claim that runs nothing answers at once. The pod is suspended while the ends are under way, not
// after them: an end can wait for its launcher or for its machine's decision, and every writer in
// the pod stops with the pod. Once every end has answered, the pod is suspended again, since a
// launch that passed its check before the move can have made the Sandbox again, and the claims are
// read again: while any of them still runs (an end failed, or its launch outran it) the row waits
// and runs again, asking each claim once more, so the slot never goes back under a running claim.
func (r *outbox) stopForBacklog(ctx context.Context, row record.OutboxRow, effect record.BacklogStop) error {
	if r.supervisor == nil {
		return errors.New("backlog stop executor has no claim supervisor")
	}
	pending := func(ctx context.Context) (bool, error) {
		issue, err := r.recordedIssue(ctx, row.Issue)
		return err == nil && issue != nil && issue.Generation == effect.Generation &&
			issue.Tree == effect.Tree && issue.BacklogAt != nil && issue.BacklogAt.Equal(effect.At), err
	}
	stands, err := pending(ctx)
	if err != nil || !stands {
		return err
	}
	machines := r.claimsOfIssue(row.Issue)
	var ends sync.WaitGroup
	answers := make([]error, len(machines))
	for i, machine := range machines {
		ends.Go(func() {
			answers[i] = machine.Handle(pg.Worker(ctx, pg.ClassOutbox), supervise.RequestEnd{
				Claim: machine.Published().Token, Reason: "the issue or an ancestor is in Dispatch backlog", CutsTurn: true,
			})
		})
	}
	suspender, suspends := r.supervisor.deps.Runtime.(runtime.IssueSuspender)
	var suspendErr error
	if suspends {
		suspendErr = suspender.SuspendIssue(ctx, row.Issue, effect.Tree, pending)
	}
	ends.Wait()
	endErr := errors.Join(answers...)
	if suspendErr != nil {
		return errors.Join(suspendErr, endErr)
	}
	if suspends {
		if err := suspender.SuspendIssue(ctx, row.Issue, effect.Tree, pending); err != nil {
			return errors.Join(err, endErr)
		}
		r.endPods(ctx, row.Issue)
	}
	if running := r.claimsOfIssueWhere(row.Issue, func(c supervise.Claim) bool { return !c.RunsNothing() }); len(running) > 0 {
		return errors.Join(wait.Errorf("the backlog stop of %s waits for %d of its claims that still run once asked to end", row.Issue, len(running)), endErr)
	}
	if endErr != nil {
		r.log.Warn("backlog stop: an end answered an error, and no claim of the issue runs", "issue", row.Issue, "error", endErr)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update issues set
			backlog_stopped = dispatch_status not in ('done', 'icebox', 'triage'),
			backlog_at = case when dispatch_status in ('done', 'icebox', 'triage') then null else backlog_at end
			where key = $1 and generation = $2 and tree = $3 and backlog_at = $4`, row.Issue,
			int64(effect.Generation), effect.Tree, effect.At)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return r.records.ReleaseSlot(ctx, tx, row.Issue)
	}); err != nil {
		return err
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("backlog-ended:%d", row.ID), intake.OwedPass{}, r.handlers...)
	return err
}

// backlogWait is the wait of a row that would write for issue, on GitHub or in its working copies,
// while Dispatch stops it in backlog, itself or through an issue above it
// (record.Issue.WantsBacklogStop), or while its stop has not yet returned through admission
// (BacklogAt): R36 of dispatch://INFRA-3570/spec lets no such write happen while the issue is
// stopped, so the row waits on its backoff (a routine wait.Errorf) and acts once the issue is back.
// what names the row's work. It answers nil for an issue no backlog stops, and for one out of the
// workflow (record.InWorkflow): a person's done while an issue above it stands in backlog leaves
// the issue's ancestor bit as it was (the engine's ObserveBacklog keeps the done's own
// transition), and Dispatch tells no done issue when that ancestor returns, so the bit can stay
// set for good. The record keeps the status of its phase through a backlog, so an issue a backlog
// stops is still in the workflow here.
func backlogWait(issue record.Issue, what string) error {
	if !issue.WantsBacklogStop() && issue.BacklogAt == nil || !record.InWorkflow(issue) {
		return nil
	}
	return routineWaiting{err: wait.Errorf("%s of %s waits for the issue's return from Dispatch backlog", what, issue.Key)}
}
