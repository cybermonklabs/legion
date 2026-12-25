package api

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskGateResult struct {
	accepted   bool
	failing    []string
	sourceTask string
	carried    []string
}

func (g *GateReader) taskMergeEvidence(ctx context.Context, w *workflowstore.TaskWorkflow, head, repo, base string, number int) (taskGateResult, error) {
	issue := w.Issue
	var producer *workflowstore.TaskAttempt
	for i := range w.Attempts {
		a := &w.Attempts[i]
		slot := w.Slot(a.TaskKey)
		if slot == nil || slot.Serves != nil || w.TaskResultAttempt(slot) != a || a.Definition.Checking() && a.Definition.Merges == nil {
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
	compared := make(map[string]bool)
	var carried []string
	carries := func(a *workflowstore.TaskAttempt) (bool, error) {
		if a == nil || !a.PassStands || a.Report == nil || !commitid.Valid(a.Report.Commit) {
			return false, nil
		}
		if a.Report.Commit == head {
			return true, nil
		}
		pass, known := compared[a.Report.Commit]
		if !known {
			var err error
			pass, err = g.acceptanceCarries(ctx, issue, repo, base, []conflicts.ForwardMergePair{{From: a.Report.Commit, To: head}})
			if err != nil {
				return false, err
			}
			compared[a.Report.Commit] = pass
		}
		if pass && !slices.Contains(carried, a.Report.ID) {
			carried = append(carried, a.Report.ID)
		}
		return pass, nil
	}
	if pass, err := carries(producer); err != nil || !pass {
		return taskGateResult{failing: []string{"task_delivery_head"}}, err
	}
	accepted := true
	passed := make(map[string]bool, len(contributors))
	var failing []string
	plannedChecks := w.MergePlanChecks(producer.Definition)
	for _, task := range w.Plan.Tasks {
		if !task.Checking() {
			continue
		}
		slot := w.Slot(task.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		a := w.TaskResultAttempt(slot)
		if task.Role == "acceptance" {
			if w.Plan.Group != "owner-alone" && (a == nil || a.LatestLaunch() == nil || a.LatestLaunch().Placement == nil ||
				a.LatestLaunch().Placement.PullRequest != number || !strings.EqualFold(a.LatestLaunch().Placement.Repository, repo)) &&
				!slices.ContainsFunc(plannedChecks, func(check workflowstore.PlanTask) bool { return check.TaskKey() == task.TaskKey() }) {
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
	if len(carried) > 0 && !slices.Contains(carried, producer.Report.ID) {
		carried = append(carried, producer.Report.ID)
	}
	return taskGateResult{accepted: accepted, failing: failing, sourceTask: producer.Task, carried: carried}, nil
}

func (g *GateReader) recordTaskCarry(ctx context.Context, issue, task, repo string, number int, base, head string, receipts []string) error {
	s := g.s
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwners(ctx, tx, store.IssueOwner(issue)); err != nil {
		return err
	}
	var eligible, recorded int
	err = tx.QueryRow(ctx, `
		with eligible as (
			select a.issue_key, r.id as receipt_id, lower(p.repo) as repository, p.number as pull_request,
			       p.base_ref, p.head_sha
			from workflow_run_reports r
			join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
			join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key
			  and coalesce(s.attempt, s.result_attempt) = a.id
			join pull_request_heads p on p.issue_key = a.issue_key and lower(p.repo) = lower($3) and p.number = $4
			join merge_window_repositories b on b.repo = lower(p.repo) and b.default_branch = p.base_ref
			where r.issue_key = $1 and r.id = any($2::text[]::uuid[]) and r.state in ('accepted', 'applied') and r.task_decision = 'pass'
			  and not s.cancelled and p.attribution_complete and p.head_sha = $6
			  and (s.closed_at is null or not exists (
			      select from workflow_task_failure_rounds round
			      where round.issue_key = s.issue_key and round.merged_into is null and a.id = any(round.failed)
			  ))
			  and (p.state = 'merged' or p.state = 'open' and b.base_sha = $5)
		), recorded as (
			insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
			select e.issue_key, e.receipt_id, e.repository, e.pull_request, e.base_ref, $5, e.head_sha from eligible e
			where (select count(*) from eligible) = cardinality($2::text[])
			on conflict do nothing
			returning receipt_id
		)
		select (select count(*) from eligible), (select count(*) from recorded)`,
		issue, receipts, repo, number, base, head).Scan(&eligible, &recorded)
	if err != nil {
		return err
	}
	if eligible != len(receipts) {
		return errReportStale
	}
	if recorded == 0 {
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
