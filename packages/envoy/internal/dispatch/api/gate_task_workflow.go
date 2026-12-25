package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskGateResult struct {
	accepted         bool
	failing          []string
	forwardedReceipt string
}

func (g *GateReader) taskMergeEvidence(ctx context.Context, w *workflowstore.TaskWorkflow, head, repo, base string, number int) (taskGateResult, error) {
	issue := w.Issue
	var producer *workflowstore.TaskAttempt
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !a.Current || a.Definition.Checking() && a.Definition.Merges == nil {
			continue
		}
		if pull := a.ResultPullRequest(); pull != nil && pull.Number == number && strings.EqualFold(pull.Repository, repo) {
			if producer != nil {
				return taskGateResult{failing: []string{"task_pull_request_binding"}}, nil
			}
			producer = a
		}
	}
	if producer == nil || !producer.PassStands || !w.SeparatelyMerges(producer.Definition) {
		return taskGateResult{failing: []string{"task_pull_request_binding"}}, nil
	}
	contributors := make(map[string]*workflowstore.TaskAttempt)
	var collect func(*workflowstore.TaskAttempt)
	collect = func(a *workflowstore.TaskAttempt) {
		if _, seen := contributors[a.TaskKey]; seen {
			return
		}
		contributors[a.TaskKey] = a
		for _, in := range a.Inputs {
			if input := w.Attempt(in.Attempt); input != nil && !input.Delivered && input.Definition.ProducesWork() {
				collect(input)
			}
		}
	}
	collect(producer)
	carries := func(a *workflowstore.TaskAttempt) (bool, error) {
		if a == nil || !a.PassStands || a.Report == nil || !commitid.Valid(a.Report.Commit) {
			return false, nil
		}
		if a.Report.Commit == head {
			return true, nil
		}
		return g.acceptanceCarries(ctx, issue, repo, base, []conflicts.ForwardMergePair{{From: a.Report.Commit, To: head}})
	}
	if pass, err := carries(producer); err != nil || !pass {
		return taskGateResult{failing: []string{"task_delivery_head"}}, err
	}
	accepted := true
	passed := make(map[string]bool, len(contributors))
	var failing []string
	for _, task := range w.Plan.Tasks {
		if !task.Checking() {
			continue
		}
		slot := w.Slot(task.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		a := w.Attempt(slot.Attempt)
		if task.Role == "acceptance" {
			if w.Plan.Group != "owner-alone" && (a == nil || a.LatestLaunch() == nil || a.LatestLaunch().Placement == nil ||
				a.LatestLaunch().Placement.PullRequest != number || !strings.EqualFold(a.LatestLaunch().Placement.Repository, repo)) &&
				!slices.ContainsFunc(task.Attests, func(name string) bool { return taskContributionNamed(contributors, name) }) {
				continue
			}
			pass, err := carries(a)
			if err != nil {
				return taskGateResult{}, err
			}
			accepted = accepted && pass
			continue
		}
		if !slices.ContainsFunc(task.Attests, func(name string) bool { return taskContributionNamed(contributors, name) }) {
			continue
		}
		ok, err := carries(a)
		if err != nil {
			return taskGateResult{}, err
		}
		if !ok {
			failing = append(failing, "task_check:"+task.ID)
			continue
		}
		for _, key := range a.Independent {
			passed[key] = true
		}
	}
	for _, task := range w.Plan.Tasks {
		if a := contributors[task.TaskKey()]; w.Plan.Group != "owner-alone" && a != nil && a.Definition.ProducesWork() && !passed[task.TaskKey()] {
			failing = append(failing, "independent_pass:"+task.ID)
		}
	}
	result := taskGateResult{accepted: accepted, failing: failing}
	if head != producer.Report.Commit {
		result.forwardedReceipt = producer.Report.ID
	}
	return result, nil
}

func (g *GateReader) recordTaskCarry(ctx context.Context, issue, receipt, repo string, number int, base, head string) error {
	s := g.s
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwners(ctx, tx, store.IssueOwner(issue)); err != nil {
		return err
	}
	var task, state string
	err = tx.QueryRow(ctx, `
		with eligible as (
			select a.issue_key, r.id as receipt_id, lower(p.repo) as repository, p.number as pull_request,
			       p.base_ref, p.head_sha, p.state, a.task_id
			from workflow_run_reports r
			join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
			join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key and s.attempt = a.id
			join pull_request_heads p on p.issue_key = a.issue_key and lower(p.repo) = lower($3) and p.number = $4
			join merge_window_repositories b on b.repo = lower(p.repo) and b.default_branch = p.base_ref
			where r.issue_key = $1 and r.id = $2 and r.state in ('accepted', 'applied') and r.task_decision = 'pass'
			  and s.closed_at is null and not s.cancelled and p.attribution_complete and p.head_sha = $6
			  and p.state in ('open', 'merged')
		), recorded as (
			insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
			select e.issue_key, e.receipt_id, e.repository, e.pull_request, e.base_ref, $5, e.head_sha from eligible e
			on conflict do nothing
			returning receipt_id
		)
		select e.task_id, e.state from eligible e join recorded using (receipt_id)`, issue, receipt, repo, number, base, head).
		Scan(&task, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state != "merged" {
		return tx.Commit(ctx)
	}
	plan, err := workflowstore.NewestPlan(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := workflowstore.TaskReadinessChanged(ctx, tx, plan, []string{task}); err != nil {
		return err
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(issue).event(
		report.TaskChangedEvent, model.Actor{Kind: "system", ID: "merge-bot"}, report.TaskChanged{Task: task}))
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, event)
	return nil
}

func taskContributionNamed(tasks map[string]*workflowstore.TaskAttempt, id string) bool {
	for _, a := range tasks {
		if a.Task == id {
			return true
		}
	}
	return false
}
