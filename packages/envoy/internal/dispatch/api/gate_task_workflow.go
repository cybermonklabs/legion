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
	accepted         bool
	failing          []string
	forwardedReceipt string
}

func (g *GateReader) taskMergeEvidence(ctx context.Context, w *workflowstore.TaskWorkflow, head, repo, base string, number int) (taskGateResult, error) {
	issue := w.Issue
	var producer *workflowstore.TaskAttempt
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if (!a.Current && !a.PassStands) || workflowstore.PlanTask(a.Definition).Checking() && a.Definition.Merges == nil {
			continue
		}
		if pull := workflowstore.ResultPullRequest(a); pull != nil && pull.Number == number && strings.EqualFold(pull.Repository, repo) {
			if producer != nil {
				return taskGateResult{failing: []string{"task_pull_request_binding"}}, nil
			}
			producer = a
		}
	}
	if producer == nil || !producer.PassStands || !w.SeparatelyMerges(workflowstore.PlanTask(producer.Definition)) {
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
			if input := w.Attempt(in.Attempt); input != nil && !input.Delivered && workflowstore.PlanTask(input.Definition).ProducesWork() {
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
		if task.Role == workflowstore.RoleAcceptance {
			if w.Plan.Group != "owner-alone" && (a == nil || a.LatestLaunch() == nil || a.LatestLaunch().Placement == nil ||
				a.LatestLaunch().Placement.PullRequest != number || !strings.EqualFold(a.LatestLaunch().Placement.Repository, repo)) &&
				!slices.ContainsFunc(task.Attests, func(name string) bool { return taskContributionNamed(w, contributors, name) }) {
				continue
			}
			pass, err := carries(a)
			if err != nil {
				return taskGateResult{}, err
			}
			accepted = accepted && pass
			continue
		}
		if !slices.ContainsFunc(task.Attests, func(name string) bool { return taskContributionNamed(w, contributors, name) }) {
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
		if a := contributors[task.TaskKey()]; w.Plan.Group != "owner-alone" && a != nil && workflowstore.PlanTask(a.Definition).ProducesWork() && !passed[task.TaskKey()] {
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
	w, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return err
	}
	task, err := w.RecordTaskCarry(ctx, tx, receipt, repo, number, base, head)
	if err != nil {
		return err
	}
	if task == "" {
		return tx.Commit(ctx)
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

func taskContributionNamed(w *workflowstore.TaskWorkflow, tasks map[string]*workflowstore.TaskAttempt, slug string) bool {
	task := w.PlanTask(slug)
	return task != nil && tasks[task.TaskKey()] != nil
}
