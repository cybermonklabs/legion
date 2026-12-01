package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// CheckStartDeadline is how long after a head is seen the daemon reads whether every check the base
// requires has started on it (dispatch://INFRA-6565 R4, gap 1): 883 seconds, the p99 of the first
// check run's start after a head push over every head of the pull requests merged in the measured
// week (dispatch://INFRA-6565/artifact/first-check-latency-md). It is the moment a required check
// with no run becomes a stall to tell, not a promise that the owner hears of it then: the read, its
// retries and the owner's session are waits of their own. No stream of check events can say a
// required check does not exist, so this one read is what does.
const CheckStartDeadline = 883 * time.Second

// armCheckStart arms the read of pr's required checks for the life of its head that begins now:
// it records that life on the pull request (record.PullRequest.CheckStart) and queues the read
// (record.StallRead), due CheckStartDeadline after now. putPullRequest arms it only where the
// record takes a head for the first time in an open life - a new pull request, a new head, a head
// the branch returns to, a reopen - so the same head seen again, a redelivered synchronize, a push
// onto the base and a restart each move it no later. A read queued for an earlier life of the
// same head stays queued, and its fence ends it unread: the life it was armed for is not the
// record's (record.CheckStart.Armed).
func (e *Engine) armCheckStart(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	now := e.now().UTC()
	if err := e.store.PutCheckStart(ctx, tx, pr.Issue, record.CheckStart{Head: pr.HeadSHA, Since: now}); err != nil {
		return err
	}
	return e.enqueueAt(ctx, tx, pr.Issue, record.StallRead{What: record.StallReadCheckStart, Number: pr.Number, Head: pr.HeadSHA, Since: now},
		now.Add(CheckStartDeadline))
}

// ArmCheckStarts arms the check-start read of each open head of an issue of the project in the
// workflow that has none armed for it (record.PullRequest.CheckStart names no life of its head):
// a head a release before this one recorded, and one whose arming the way back dropped. No push
// clock of such a head is known, so the boot is its first observation, and the read is due
// CheckStartDeadline after it. A head armed already - its read queued or already run - is left as
// it is, so a restart neither moves a read later nor reads a head twice. The daemon runs it once at
// each boot under the lock every fact applies under; it answers how many heads it armed.
func (e *Engine) ArmCheckStarts(ctx context.Context, tx pgx.Tx) (int, error) {
	open, err := e.store.OpenPullRequests(ctx, tx, e.cfg.Project)
	if err != nil {
		return 0, err
	}
	armed := 0
	for _, pr := range open {
		if pr.State != record.PullRequestOpen || pr.CheckStart.Head == pr.HeadSHA {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, pr.Issue)
		if err != nil {
			return armed, err
		}
		if issue == nil || !record.InWorkflow(*issue) {
			continue
		}
		if err := e.armCheckStart(ctx, tx, pr); err != nil {
			return armed, err
		}
		armed++
	}
	return armed, nil
}

// checkStartRead applies the read of a head's required checks (intake.CheckStartRead): each
// required check the read found no run or status of is told to the phase owner as a stall of its
// own (checks-missing), and each the read found, or the base no longer requires, is resolved. A read
// that failed every attempt tells that the checks could not be read (checks-unread), and says
// nothing of which check started; a read that answered resolves that. A read of a head the record
// no longer holds, of an earlier life of the head (record.CheckStart.Armed), of a pull request that
// is not open, or of an issue out of the workflow, changes nothing.
//
// The read is made outside this transaction, so a check can start after GitHub answered it and
// its progress be applied first: a start the record keeps (record.PullRequest.ChecksProgress) wins
// over the read's older absence of it. A required check any App may run is started by any run or
// status of its name the record keeps. One the base holds to an App is started only by that App's
// run, which a progress cannot name: a kept run of its name that the read did not see (by its id)
// may be that App's, so the check is neither told missing nor resolved, and the head is read again
// at once (queueCheckRecheck); a run the read saw is another App's. Rechecks keep the same
// protection: unresolved evidence owes a row newer than the completing row, no earlier
// than the executor's read backoff, while a different run's obligation remains independent.
//
// What the read found of each check run and commit status is then weighed as a progress is
// (applyCheckObservations), so a failure whose progress never reached the daemon - one applied
// before its head was recorded, which the current-head fence drops, or one an earlier daemon
// decoded no fact of - is told once this eligible read succeeds.
func (e *Engine) checkStartRead(ctx context.Context, tx pgx.Tx, fact intake.CheckStartRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || !record.InWorkflow(*issue) {
		return intake.Result{}, err
	}
	pr, err := e.store.PullRequestRow(ctx, tx, fact.Issue)
	if err != nil || pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != fact.Head || pr.Number != fact.Number ||
		!pr.CheckStart.Armed(fact.Head, fact.Since) {
		return intake.Result{}, err
	}
	if fact.Unread != "" {
		return intake.Result{}, e.tellStall(ctx, tx, *issue, record.StallChecksUnread, "", fmt.Sprintf(
			"The daemon could not read whether the checks the base requires started on head %s of pull request https://github.com/%s/pull/%d, %s after the head was seen: %s. "+
				"Read the head's checks on GitHub; a required check that never started needs its workflow, its trigger or its name fixed.",
			pr.HeadSHA, pr.Repo, pr.Number, CheckStartDeadline, fact.Unread))
	}
	if err := e.resolveStall(ctx, tx, *issue, record.StallChecksUnread, ""); err != nil {
		return intake.Result{}, err
	}
	missing := map[string]bool{}
	rechecks := map[string]int64{}
	wrongApps := map[string][]int64{}
	for _, check := range fact.Missing {
		if check.App != 0 {
			wrongApps[check.Context] = check.Runs
		}
		run, ran := pr.ChecksProgress["check:"+check.Context]
		_, reported := pr.ChecksProgress["status:"+check.Context]
		switch {
		case check.App == 0 && (ran || reported):
			continue
		case check.App != 0 && ran && run.ID != 0 && !slices.Contains(check.Runs, run.ID):
			missing[check.Context], rechecks[check.Context] = true, run.ID
			continue
		}
		missing[check.Context] = true
		held := ""
		if check.App != 0 {
			held = fmt.Sprintf(" from the GitHub App %d", check.App)
		}
		if err := e.tellStallOf(ctx, tx, *issue, record.StallNoticeState{Cause: record.StallChecksMissing, Detail: check.Context, App: check.App, Body: fmt.Sprintf(
			"The check %q the base requires%s has no run and no status on head %s of pull request https://github.com/%s/pull/%d, %s after the head was seen. "+
				"GitHub will not merge the head without it: fix the workflow, its trigger or the required name, or push again.",
			check.Context, held, pr.HeadSHA, pr.Repo, pr.Number, CheckStartDeadline)}); err != nil {
			return intake.Result{}, err
		}
	}
	pr.CheckStart.WrongAppRuns = wrongApps
	if err := e.store.PutCheckStart(ctx, tx, pr.Issue, pr.CheckStart); err != nil {
		return intake.Result{}, err
	}
	for context, id := range rechecks {
		if err := e.queueCheckRecheck(ctx, tx, *pr, context, id, fact.RowID, fact.RetryAt); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.resolveStalls(ctx, tx, *issue, record.StallChecksMissing, func(detail string) bool {
		return !missing[detail]
	}); err != nil {
		return intake.Result{}, err
	}
	// What the read found of each run and status is weighed as a progress is, so a failure whose
	// progress never reached the daemon is told now; one a progress told already, or a newer one,
	// changes nothing.
	return intake.Result{}, e.applyCheckObservations(ctx, tx, pr.Repo, pr.Number, pr.HeadSHA,
		progressObservations(pr.Repo, pr.Number, pr.HeadSHA, fact.Checks, fact.Statuses), true)
}

// missingStarted resolves the checks-missing stall of each required check any App may run that
// the observations name: any run or status of its name is a start of it. A check the base holds to
// an App (record.StallNoticeState.App) is no such stall: a status never satisfies it, and a run of
// its name, whose App neither a progress nor a settlement names, queues a read of the head at once
// (queueCheckRecheck) whose answer resolves or keeps it, while its notice stays owed.
func (e *Engine) missingStarted(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest, observations []checkObservation) error {
	ran, reported := map[string]int64{}, map[string]bool{}
	for _, observation := range observations {
		if name, ok := strings.CutPrefix(observation.key, "check:"); ok {
			ran[name] = observation.seen.ID
		} else {
			reported[strings.TrimPrefix(observation.key, "status:")] = true
		}
	}
	started := map[string]bool{}
	for _, notice := range pr.StallNotices {
		if notice.Head != pr.HeadSHA || notice.Cause != record.StallChecksMissing {
			continue
		}
		id, run := ran[notice.Detail]
		switch {
		case notice.App == 0 && (run || reported[notice.Detail]):
			started[notice.Detail] = true
		case notice.App != 0 && run && !slices.Contains(pr.CheckStart.WrongAppRuns[notice.Detail], id):
			if err := e.queueCheckRecheck(ctx, tx, pr, notice.Detail, id, 0, time.Time{}); err != nil {
				return err
			}
		}
	}
	if len(started) == 0 {
		return nil
	}
	return e.resolveStalls(ctx, tx, issue, record.StallChecksMissing, func(detail string) bool { return started[detail] })
}

// queueCheckRecheck durably owes a read for a context's unseen run, no earlier than at. Repeated
// observations share a row; when afterRow is set, only a newer row can stand for that completing
// read's successor. Older rows may still be completing under their own leases. Another run has
// a distinct basis, so completing an older read cannot consume its obligation.
func (e *Engine) queueCheckRecheck(ctx context.Context, tx pgx.Tx, pr record.PullRequest, context string, id, afterRow int64, at time.Time) error {
	if pr.CheckStart.Head != pr.HeadSHA {
		return nil
	}
	basis := fmt.Sprintf("%s:%d", context, id)
	if queued, err := e.store.QueuedStallRead(ctx, tx, pr.Issue, record.StallReadCheckRecheck, pr.HeadSHA, pr.CheckStart.Since, basis, afterRow); err != nil || queued {
		return err
	}
	if at.IsZero() {
		at = e.now().UTC()
	}
	return e.enqueueAt(ctx, tx, pr.Issue, record.StallRead{What: record.StallReadCheckRecheck, Number: pr.Number, Head: pr.HeadSHA, Since: pr.CheckStart.Since, Basis: basis}, at)
}
