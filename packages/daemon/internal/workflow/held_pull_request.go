package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// HeldPullRequestReadAt reads the report and recorded pull request of a task that remains in
// implementing after its completion.
func (e *Engine) HeldPullRequestReadAt(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (record.HeldPullRequestRead, *record.PullRequest, bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.HeldPullRequestRead{}, nil, false, err
	}
	return e.HeldPullRequestReadIn(ctx, tx, issue, stored, task, nil)
}

// HeldPullRequestReadIn also returns the pull request already bound to the task. The startup
// inventory has read the plan already and must not read the same pull request inline.
// If phases is provided, it reads the issue's phase rows in tx; an empty result means no rows.
func (e *Engine) HeldPullRequestReadIn(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task string, phases func() ([]record.PhaseRow, error)) (record.HeldPullRequestRead, *record.PullRequest, bool, error) {
	s, ok := scopeOrNoPlan(issue, stored, task)
	if !ok || s.walk.storedTask() != task {
		return record.HeldPullRequestRead{}, nil, false, nil
	}
	return e.heldPullRequestReadOn(ctx, tx, s, phases)
}

func (e *Engine) heldPullRequestReadOn(ctx context.Context, tx pgx.Tx, s TaskScope, phases func() ([]record.PhaseRow, error)) (record.HeldPullRequestRead, *record.PullRequest, bool, error) {
	issue := s.issue
	if issue.Generation == 0 || record.OutOfWorkflow(issue.Status) || s.at() != phase.Implementing || s.walk.Wait != record.StepWaitNone {
		return record.HeldPullRequestRead{}, nil, false, nil
	}
	if s.walk.Stored && s.walk.State != record.TaskRunning {
		return record.HeldPullRequestRead{}, nil, false, nil
	}
	var rows []record.PhaseRow
	var err error
	if phases == nil {
		rows, err = e.store.Phases(ctx, tx, issue.Key)
	} else {
		rows, err = phases()
	}
	if err != nil {
		return record.HeldPullRequestRead{}, nil, false, err
	}
	row := phaseRowIn(rows, issue, s.walk, claim.RoleImplementer)
	if row.HandoffCommit == "" {
		return record.HeldPullRequestRead{}, nil, false, nil
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || pr != nil && pr.State == record.PullRequestMerged {
		return record.HeldPullRequestRead{}, nil, false, err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return record.HeldPullRequestRead{}, nil, false, err
	}
	return record.HeldPullRequestRead{
		Task: s.walk.storedTask(), Generation: issue.Generation, Commit: row.HandoffCommit,
		Record: row.HandoffRecord, Version: uint64(row.HandoffVersion),
	}, pr, true, nil
}

// EnqueueHeldPullRequestRead keeps one pending row for this report without resetting a retry.
// Its callers hold the exclusive project barrier across the check and insertion.
func (e *Engine) EnqueueHeldPullRequestRead(ctx context.Context, tx pgx.Tx, issue string, payload record.HeldPullRequestRead) error {
	row, err := record.NewOutboxRow(issue, payload, e.now())
	if err != nil {
		return err
	}
	if queued, err := e.store.HeldPullRequestReadQueued(ctx, tx, row); err != nil || queued {
		return err
	}
	return e.store.Enqueue(ctx, tx, row)
}

func (e *Engine) queueHeldHandoffRead(ctx context.Context, tx pgx.Tx, fact intake.HandoffComplete) (intake.Result, error) {
	if fact.Role != claim.RoleImplementer || fact.Commit == "" || fact.HandoffRecord == "" ||
		fact.Serving != 0 && fact.Serving != fact.Generation {
		return intake.Result{}, nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation {
		return intake.Result{}, err
	}
	var read record.HeldPullRequestRead
	var pr *record.PullRequest
	var held bool
	if fact.Task != "" {
		read, pr, held, err = e.HeldPullRequestReadAt(ctx, tx, *issue, fact.Task)
	} else {
		s, ok, scopeErr := e.completionScope(ctx, tx, *issue, fact)
		if scopeErr != nil || !ok {
			return intake.Result{}, scopeErr
		}
		read, pr, held, err = e.heldPullRequestReadOn(ctx, tx, s, nil)
	}
	// The core handles this fact first. Intake still runs this handler after a refusal, so
	// only queue work when the current row holds this exact report, not another at its head.
	if err != nil || !held || read.Commit != fact.Commit || read.Record != fact.HandoffRecord || read.Version != uint64(fact.HandoffVersion) {
		return intake.Result{}, err
	}
	if err := e.EnqueueHeldPullRequestRead(ctx, tx, issue.Key, read); err != nil {
		return intake.Result{}, err
	}
	if pr == nil && fact.Claim != "" {
		if err := e.tellHeldReportWaitingForPullRequest(ctx, tx, issue.Key, read, fact.Claim); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{HeldPullRequestReadQueued: true}, nil
}

const heldReportWaitingForPullRequest = "Your report waits until the daemon records its pull request. If you have not opened it, open it now."

func (e *Engine) tellHeldReportWaitingForPullRequest(ctx context.Context, tx pgx.Tx, issue string, read record.HeldPullRequestRead, worker claim.Token) error {
	key := fmt.Sprintf("%s:%d:%q:%q:%d", issue, read.Generation, read.Task, read.Record, read.Version)
	fresh, err := e.store.MarkProcessed(ctx, tx, "held-report-waiting-for-pull-request", key)
	if err != nil || !fresh {
		return err
	}
	return e.enqueue(ctx, tx, issue, record.RoleMessage{Role: string(worker), Body: heldReportWaitingForPullRequest, WaitForClaim: true})
}
