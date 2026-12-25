package api

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (g *GateReader) taskMergeEvidence(ctx context.Context, w *workflowstore.TaskWorkflow, head, repo, base string, number int) (bool, []string, error) {
	issue := w.Issue
	var producer *workflowstore.TaskAttempt
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !a.Current || a.Definition.Checking() && a.Definition.Merges == nil {
			continue
		}
		if launch := a.LatestLaunch(); launch != nil && launch.Placement != nil && launch.Placement.PullRequest == number && strings.EqualFold(launch.Placement.Repository, repo) {
			if producer != nil {
				return false, []string{"task_pull_request_binding"}, nil
			}
			producer = a
		}
	}
	if producer == nil || !producer.PassStands || !w.SeparatelyMerges(producer.Definition) {
		return false, []string{"task_pull_request_binding"}, nil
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
		return false, []string{"task_delivery_head"}, err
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
				return false, nil, err
			}
			accepted = accepted && pass
			continue
		}
		if !slices.ContainsFunc(task.Attests, func(name string) bool { return taskContributionNamed(contributors, name) }) {
			continue
		}
		ok, err := carries(a)
		if err != nil {
			return false, nil, err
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
	return accepted, failing, nil
}

func taskContributionNamed(tasks map[string]*workflowstore.TaskAttempt, id string) bool {
	for _, a := range tasks {
		if a.Task == id {
			return true
		}
	}
	return false
}
