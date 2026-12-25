package api

import (
	"context"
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

func (g *GateReader) taskMergeEvidence(ctx context.Context, w *workflowstore.TaskWorkflow, head, repo, base string, number int) (bool, []string, error) {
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
	compared := make(map[string]bool)
	var earlier []string
	carries := func(a *workflowstore.TaskAttempt) (bool, error) {
		if a == nil || !a.PassStands || a.Report == nil || !commitid.Valid(a.Report.Commit) {
			return false, nil
		}
		if a.Report.Commit == head {
			return true, nil
		}
		if pass, known := compared[a.Report.Commit]; known {
			return pass, nil
		}
		pass, err := g.acceptanceCarries(ctx, issue, repo, base, []conflicts.ForwardMergePair{{From: a.Report.Commit, To: head}})
		if err == nil {
			compared[a.Report.Commit] = pass
			if pass {
				earlier = append(earlier, a.Report.Commit)
			}
		}
		return pass, err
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
		a := w.TaskResultAttempt(slot)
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
	if len(earlier) != 0 {
		if err := g.publishTaskForwardMerges(ctx, issue, producer, repo, number, head, base, earlier); err != nil {
			return false, nil, err
		}
	}
	return accepted, failing, nil
}

func (g *GateReader) publishTaskForwardMerges(ctx context.Context, issue string, source *workflowstore.TaskAttempt, repo string,
	number int, head, base string, earlier []string) error {
	var wake model.Event
	err := pgx.BeginFunc(ctx, g.s.deps.Store.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			return err
		}
		recorded, err := workflowstore.RecordTaskForwardMerges(ctx, tx, issue, repo, number, head, base, earlier)
		if err != nil || !recorded {
			return err
		}
		plan, err := workflowstore.NewestPlan(ctx, tx, issue)
		if err != nil {
			return err
		}
		if plan.TaskForm() {
			for _, task := range plan.Tasks {
				if task.TaskKey() == source.TaskKey {
					if err := workflowstore.TaskReadinessChanged(ctx, tx, plan, []string{task.ID}); err != nil {
						return err
					}
					break
				}
			}
		}
		wake, err = g.s.deps.Events.Append(ctx, tx, issueOwner(issue).event(report.TaskChangedEvent,
			model.Actor{Kind: "system", ID: "dispatch-merge-gate"}, report.TaskChanged{Task: source.TaskKey}))
		return err
	})
	if err == nil && wake.Seq != 0 {
		g.s.publish(ctx, wake)
	}
	return err
}

func taskContributionNamed(tasks map[string]*workflowstore.TaskAttempt, id string) bool {
	for _, a := range tasks {
		if a.Task == id {
			return true
		}
	}
	return false
}
