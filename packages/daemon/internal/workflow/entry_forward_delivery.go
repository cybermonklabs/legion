package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// sharedMerger is the plan case where separate tasks use the issue's one merger claim.
// A completed sibling still counts: that sibling may have used this same launch.
func sharedMerger(s TaskScope) bool {
	if s.plan == nil {
		return false
	}
	n := 0
	for _, t := range s.plan.Tasks {
		if t.State != record.TaskLeft && (t.Place.Kind == record.PlaceMerge || s.plan.TaskMerges(t)) {
			n++
			if n == 2 {
				return true
			}
		}
	}
	return false
}

// writeScopedForwardAsk keeps a selected ask with the busy task's saved start, or binds it to
// the run the start just recorded. Only the guarded executor can deliver the latter, after the
// merger confirms that exact entry. A sibling's launch is neither told nor credited here.
func (e *Engine) writeScopedForwardAsk(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest, token claim.Token, reask bool) error {
	if row, ok := s.plan.TaskOf(s.walk.Task); ok && row.StepWait == record.StepWaitAgent && row.StepWaitSince != nil {
		start := row.WaitedStart
		start.AgentWaitEffect = row.AgentWaitEffect
		start.ForwardAsk = &record.SavedForwardAsk{Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA,
			Role: pr.MergeForward.Asked(), Recipient: token, AskedAt: pr.MergeForward.AskedAt, Generation: s.issue.Generation,
			Task: row.Task, Place: row.Place, WaitEffect: row.AgentWaitEffect, WaitSince: *row.StepWaitSince, Reask: reask}
		return e.store.KeepWaitedStart(ctx, tx, s.issue.Key, s.issue.Generation, row.Task, start)
	}
	queued, err := queueForwardStart(ctx, e.store, tx, s, pr, token, e.now())
	if err == nil && queued && reask {
		e.logEntryReask(ctx, s, pr, 0)
	}
	return err
}

func startOwnsForwardAsk(row record.PlanTask, role claim.Role) bool {
	a := row.ForwardAsk
	return a != nil && role == claim.RoleMerger && a.Role == role && row.StepWait == record.StepWaitAgent &&
		row.StepWaitSince != nil && row.StepWaitSince.Equal(a.WaitSince) && row.AgentWaitEffect == a.WaitEffect &&
		row.Generation == a.Generation && row.Task == a.Task && row.Place == a.Place
}

// giveWaitedForwardAsk is called only after the named saved start wrote its run. Its ask is
// revalidated by identity, then the outbox waits for confirmation of that exact run, not a ready
// from the launch's current occupant. The intent clears with the saved start in this transaction.
func (e *Engine) giveWaitedForwardAsk(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PlanTask, role claim.Role) error {
	if !startOwnsForwardAsk(row, role) {
		return nil
	}
	a := row.ForwardAsk
	pr, err := e.store.PullRequestByNumber(ctx, tx, a.Repo, a.Number)
	if err != nil || pr == nil || pr.Issue != s.issue.Key || !sameScopedAsk(*pr, a.Head, a.Role, a.AskedAt, s) {
		return err
	}
	queued, err := queueForwardStart(ctx, e.store, tx, s, *pr, a.Recipient, e.now())
	if err == nil && queued && a.Reask {
		e.logEntryReask(ctx, s, *pr, 0)
	}
	return err
}

func sameScopedAsk(pr record.PullRequest, head string, role claim.Role, askedAt time.Time, s TaskScope) bool {
	if pr.HeadSHA != head || !record.InWorkflow(s.issue) {
		return false
	}
	ask, owed := record.OwedMergeForward(pr, s.issue, nil, s.standsAt())
	return owed && ask.Asked() == role && ask.AskedAt.Equal(askedAt)
}

func queueForwardStart(ctx context.Context, records record.Store, tx pgx.Tx, s TaskScope, pr record.PullRequest, token claim.Token, now time.Time) (bool, error) {
	run, found, err := records.LastRunOfRole(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, claim.RoleMerger)
	if err != nil || !found || run.Mark != record.RunOpen || run.Claim != token || run.Entry.Entry <= 0 ||
		run.Ref.Place().TaskPlace() != s.walk.Place {
		return false, err
	}
	return enqueueScopedForward(ctx, records, tx, s, pr, token, run.Entry.Entry, 0, now)
}

// queueServingForward is the single resend gate: queued or given work is not serving. In
// particular, launch-ready, reopen, and the end of another ask can never send a busy sibling's ask.
func queueServingForward(ctx context.Context, records record.Store, tx pgx.Tx, s TaskScope, pr record.PullRequest, token claim.Token, now time.Time) (bool, error) {
	if s.walk.Wait != record.StepWaitNone {
		return false, nil
	}
	claims, err := records.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil || claims[token] == nil {
		return false, err
	}
	c, err := store.ClaimTx(ctx, tx, token)
	if err != nil || c.Token == "" || c.Generation == 0 || supervise.FailedOrRetired(c.State) {
		return false, err
	}
	gen, entry := c.ConfirmedMergeEntry()
	if gen != s.issue.Generation || entry == 0 {
		return false, nil
	}
	run, found, err := records.RunOfEntry(ctx, tx, s.issue.Key, gen, token, claim.RoleMerger, entry)
	if err != nil || !found || !scopedRunMatches(run, record.ScopedForwardEntry{Generation: gen, Task: s.walk.Task, Place: s.walk.Place, Entry: entry}) {
		return false, err
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, s.issue.Tree); err != nil || lingers {
		return false, err
	}
	return enqueueScopedForward(ctx, records, tx, s, pr, token, entry, c.Generation, now)
}

func enqueueScopedForward(ctx context.Context, records record.Store, tx pgx.Tx, s TaskScope, pr record.PullRequest, token claim.Token, entry int64, launch uint64, now time.Time) (bool, error) {
	target := record.ScopedForwardEntry{Generation: s.issue.Generation, Task: s.walk.Task, Place: s.walk.Place, Entry: entry}
	if receipt := pr.MergeForward.ScopedReceipt; launch > 0 && receipt != nil && receipt.Target == target && receipt.Recipient == token && receipt.Launch >= launch {
		return false, nil
	}
	msg, err := mergeForwardMessageOf(s.issue, phase.Merging, pr, claim.RoleMerger, token, record.MergeForwardAsk)
	if err != nil {
		return false, err
	}
	msg.SentLaunch = launch
	row, err := queuedRow(ctx, tx, records, s.issue.Key, record.ScopedForwardAsk{MergeForwardMessage: msg, Target: target, AskedAt: pr.MergeForward.AskedAt}, now)
	if err != nil {
		return false, err
	}
	var queued bool
	// The initial row (without a launch) already owes this entry's first confirmed delivery.
	// A row for a different entry, ask or specific launch cannot suppress this one.
	if err := tx.QueryRow(ctx, `select exists (select from outbox where issue = $1 and kind = $2
		and (payload - 'sentLaunch') = ($3::jsonb - 'sentLaunch')
		and (not (payload ? 'sentLaunch') or payload->>'sentLaunch' = $3::jsonb->>'sentLaunch'))`, row.Issue, string(row.Kind), row.Payload).Scan(&queued); err != nil || queued {
		return false, err
	}
	return true, records.Enqueue(ctx, tx, row)
}

func scopedRunMatches(run record.Run, target record.ScopedForwardEntry) bool {
	return run.Mark == record.RunOpen && run.Ref.Generation() == target.Generation && run.Ref.Task().String() == target.Task &&
		run.Ref.Place().TaskPlace() == target.Place && run.Entry.Entry == target.Entry
}

// ScopedForwardAt is the guarded executor's record read, repeated under the fact and claim
// ordering before it publishes. It reads only the selected PR and run, never an alternate row.
func ScopedForwardAt(ctx context.Context, records record.Store, tx pgx.Tx, issue string, ask record.ScopedForwardAsk, token claim.Token) (*record.PullRequest, error) {
	i, err := records.Issue(ctx, tx, issue)
	if err != nil || i == nil || i.Generation != ask.Target.Generation {
		return nil, err
	}
	stored, err := records.Plan(ctx, tx, issue, i.Generation)
	if err != nil || stored == nil {
		return nil, err
	}
	s, ok := entryScope(*i, stored, ask.Target.Task)
	if !ok || s.walk.Place != ask.Target.Place || s.walk.State != record.TaskRunning || s.walk.Wait != record.StepWaitNone {
		return nil, nil
	}
	run, found, err := records.RunOfEntry(ctx, tx, issue, i.Generation, token, ask.Role, ask.Target.Entry)
	if err != nil || !found || !scopedRunMatches(run, ask.Target) {
		return nil, err
	}
	pr, err := records.PullRequestByNumber(ctx, tx, ask.Repo, ask.PullRequest)
	if err != nil || pr == nil || pr.Issue != issue || !sameScopedAsk(*pr, ask.Head, ask.Role, ask.AskedAt, s) {
		return nil, err
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, i.Tree); err != nil || lingers {
		return nil, err
	}
	return pr, nil
}
