package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) checkState(ctx context.Context, tx pgx.Tx, fact intake.DispatchCheckState) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	changed, err := e.store.PutCheckSet(ctx, tx, fact.Key, fact.Repo, fact.Head, fact.Checks, fact.Mark.Seq)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Check != "" {
		state := record.HeldCheckState{Issue: fact.Key, Repo: fact.Repo, Head: fact.Head, Check: fact.Check,
			State: fact.State, Reason: fact.Reason, CICase: fact.CICase, Roles: fact.Roles, Seq: fact.Mark.Seq}
		stateChanged, err := e.store.PutCheckState(ctx, tx, state)
		if err != nil {
			return intake.Result{}, err
		}
		changed = changed || stateChanged
		if conclusion := cievidence.Conclusion(fact.CICase); stateChanged && len(fact.FailedCIRunIDs) > 0 && conclusion.Ended() && conclusion.Class() == cievidence.ClassFail {
			if err := e.tellCheckFailure(ctx, tx, *issue, fact); err != nil {
				return intake.Result{}, err
			}
		}
	}
	if err := e.store.RaiseCheckStatesSerial(ctx, tx, fact.Key, fact.Mark.Seq, fact.Serial); err != nil {
		return intake.Result{}, err
	}
	if changed {
		e.logOnCommit(ctx, "workflow: a check state is held", "issue", fact.Key, "check", fact.Check, "repo", fact.Repo, "head", fact.Head,
			"state", fact.State, "reason", fact.Reason)
	}
	return intake.Result{}, nil
}

const checkFailureDelivery = "check-failure-delivery"

func checkFailureHead(pr record.PullRequest) string {
	return pr.Issue + ":" + strings.ToLower(pr.Repo) + ":" + pr.HeadSHA + "/"
}

func (e *Engine) tellCheckFailure(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchCheckState) error {
	if !record.InWorkflow(issue) || issue.Phase == phase.AwaitingChildren {
		return nil
	}
	for _, number := range fact.PullRequests {
		pr, err := e.pullRequest(ctx, tx, fact.Repo, number)
		if err != nil {
			return err
		}
		if pr == nil || pr.Issue != issue.Key || pr.State != record.PullRequestOpen || pr.HeadSHA != fact.Head {
			continue
		}
		scope, err := pullRequestScope(ctx, e.store, tx, issue, *pr)
		if err != nil {
			return err
		}
		at := scope.standsAt()
		role, assigned := implementationAgent(scope.walk, at)
		if !assigned || at == phase.Merging || at == phase.AwaitingChildren {
			continue
		}
		runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		worker, err := settlementWorker(scope, role, runs)
		if err != nil {
			return err
		}
		recipients := []roleRecipient{{issue: issue.Key, role: role, row: issue.Key, worker: worker}}
		addressed, err := e.addressRoles(ctx, tx, issue.Project, recipients, nil, runs)
		if err != nil {
			return err
		}
		if len(addressed) == 0 {
			continue
		}
		recipient := string(addressed[0].token)
		key := checkFailureHead(*pr) + scope.walk.Task + "/" + recipient + "/"
		first, err := e.markCheckFailureDelivery(ctx, tx, key, fact.FailedCIRunIDs)
		if err != nil {
			return err
		}
		if first {
			body := fmt.Sprintf("The CI job for check %q failed for %s at %s.\nEvidence: dispatch://%s/artifact/verification-md#b-%s",
				fact.Check, prName(pr.Repo, pr.Number), fact.Head, issue.Key, fact.Check)
			if err := e.enqueue(ctx, tx, issue.Key, record.RoleMessage{Role: recipient, Body: body}); err != nil {
				return err
			}
		}
	}
	return nil
}

const ciRunPrefix = "ci-run:"

func (e *Engine) markCheckFailureDelivery(ctx context.Context, tx pgx.Tx, key string, failedIDs []int64) (bool, error) {
	first := false
	for _, id := range failedIDs {
		marked, err := e.store.MarkProcessed(ctx, tx, checkFailureDelivery, key+ciRunPrefix+strconv.FormatInt(id, 10))
		if err != nil {
			return false, err
		}
		first = first || marked
	}
	return first, nil
}

func deliveredCheckFailures(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (map[string]map[int64]bool, error) {
	if !hasFailedCheck(pr) || pr.CheckedHead != pr.HeadSHA {
		return nil, nil
	}
	prefix := checkFailureHead(pr)
	marks, err := record.ProcessedUnder(ctx, tx, checkFailureDelivery, prefix)
	if err != nil || len(marks) == 0 {
		return nil, err
	}
	delivered := make(map[string]map[int64]bool)
	for _, mark := range marks {
		_, payload, _ := strings.Cut(strings.TrimPrefix(mark, prefix), "/")
		recipient, run, _ := strings.Cut(payload, "/")
		raw, ok := strings.CutPrefix(run, ciRunPrefix)
		if !ok {
			continue
		}
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			if delivered[recipient] == nil {
				delivered[recipient] = make(map[int64]bool)
			}
			delivered[recipient][id] = true
		}
	}
	return delivered, nil
}

func hasFailedCheck(pr record.PullRequest) bool {
	if len(pr.Failing) > 0 {
		return true
	}
	if report := pr.CurrentReport(); report != nil {
		return slices.ContainsFunc(report.Details, func(run record.CheckRunDetail) bool {
			return run.Disposition == record.DispositionCurrent && run.Group == record.GroupFailed
		})
	}
	return false
}

func deliveredFailureRun(run record.CheckRunDetail, told map[int64]bool) bool {
	return told[run.ID] && run.Disposition == record.DispositionCurrent && run.Group == record.GroupFailed
}

func withoutDeliveredCheckFailures(pr record.PullRequest, told map[int64]bool) (record.PullRequest, bool) {
	if len(told) == 0 {
		return pr, false
	}
	var reported []string
	pr.CheckRuns = slices.DeleteFunc(slices.Clone(pr.CheckRuns), func(run record.AttemptRun) bool {
		id := run.ID
		if run.RanNothing() && run.Verdict.ID != 0 {
			id = run.Verdict.ID
		}
		if told[id] && slices.Contains(pr.Failing, run.Name) {
			reported = append(reported, run.Name)
			return true
		}
		return false
	})
	beforeFailing := len(pr.Failing)
	pr.Failing = slices.DeleteFunc(slices.Clone(pr.Failing), func(name string) bool { return slices.Contains(reported, name) })
	omitted := len(pr.Failing) != beforeFailing
	if report := pr.CurrentReport(); report != nil {
		omitted = omitted || slices.ContainsFunc(report.Details, func(run record.CheckRunDetail) bool {
			return deliveredFailureRun(run, told)
		})
	}
	return pr, omitted
}
