package legionkit

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// WorkflowPullSight is what one reader of an issue's workflow may see of its pull requests. Holds says whether the reader is the
// daemon that runs an attempt, and of a nil attempt whether it is the daemon of the issue's own project. It is nil for everybody else.
type WorkflowPullSight struct {
	Cut   workflowstore.PullCut
	Holds func(*report.TaskAttempt) bool
}

func (sight WorkflowPullSight) ownDaemon() bool { return sight.Holds != nil && sight.Holds(nil) }

func (sight WorkflowPullSight) shows(repository string, number int) bool {
	return sight.Cut.ResultPull(&report.ResultPullRequest{Repository: repository, Number: number}, sight.ownDaemon()) != nil
}

// ReadWorkflowPullSight reads the sight of the reader that ctx holds, who is writer. merged is pulls that the answer names beside
// the workflow. Who sees every row gets a sight that cuts nothing.
func ReadWorkflowPullSight(ctx context.Context, q store.Queryer, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, merged []workflowstore.LegacyMergedPull) (WorkflowPullSight, error) {
	reader, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(reader) {
		return WorkflowPullSight{}, nil
	}
	extra := make([]workflowstore.PullCutObservation, 0, len(merged))
	for _, pull := range merged {
		extra = append(extra, workflowstore.PullCutObservation{
			PullReference: workflowstore.PullReference{Repository: pull.Repository, Number: pull.Number}, Commits: []string{pull.Head}, Branch: pull.Branch,
		})
	}
	observations, err := workflow.ReadAnswerPullObservations(ctx, q, extra...)
	if err != nil {
		return WorkflowPullSight{}, err
	}
	hidden, ofHiddenRepository, err := HiddenWorkflowPulls(ctx, q, reader, observations)
	if err != nil || len(hidden) == 0 {
		return WorkflowPullSight{Cut: workflowstore.NewPullCut(nil, observations, nil)}, err
	}
	var branches []string
	for _, observation := range observations {
		branches = append(branches, strings.ToUpper(observation.Branch))
	}
	for _, pull := range workflow.PullRequests {
		branches = append(branches, strings.ToUpper(pull.OriginalBranch), strings.ToUpper(pull.Base))
	}
	hiddenKeys, err := core.HiddenIssueKeys(ctx, q, attributiontext.Keys(branches...))
	if err != nil {
		return WorkflowPullSight{}, err
	}
	cut := workflowstore.NewPullCut(hidden, observations, func(branch string) bool {
		return !slices.ContainsFunc(attributiontext.Keys(strings.ToUpper(branch)), func(key string) bool { return hiddenKeys[key] })
	}).WithSourceHidden(ofHiddenRepository, observations)
	return DaemonPullSight(ctx, q, writer, workflow, cut)
}

// HiddenWorkflowPulls answers the pull requests of observations that reader may not see, as the GitHub proxy decides it, and those
// of them whose repository only projects hidden from reader name.
func HiddenWorkflowPulls(ctx context.Context, q store.Queryer, reader model.Viewer, observations []workflowstore.PullCutObservation) (hidden, ofHiddenRepository []workflowstore.PullReference, err error) {
	var pulls []delivery.PullRequestKey
	for _, observation := range observations {
		pull := delivery.PullRequestKey{Repo: strings.ToLower(observation.Repository), Number: observation.Number}
		if pull.Number > 0 && pull.Repo != "" && !slices.Contains(pulls, pull) {
			pulls = append(pulls, pull)
		}
	}
	sights, err := core.PullRequestSights(ctx, q, reader, pulls)
	if err != nil {
		return nil, nil, err
	}
	hiddenRepositories := map[string]bool{}
	for _, pull := range pulls {
		sight := sights[pull]
		if sight.Held && !sight.Hidden {
			continue
		}
		hides, asked := hiddenRepositories[pull.Repo]
		if !asked {
			projects, err := events.RepositoryProjects(ctx, q, pull.Repo)
			if err != nil {
				return nil, nil, err
			}
			hides = len(projects) > 0 && !slices.ContainsFunc(projects, reader.Reads)
			hiddenRepositories[pull.Repo] = hides
		}
		reference := workflowstore.PullReference{Repository: pull.Repo, Number: pull.Number}
		if hides {
			ofHiddenRepository = append(ofHiddenRepository, reference)
		}
		if hides || sight.Hidden {
			hidden = append(hidden, reference)
		}
	}
	return hidden, ofHiddenRepository, nil
}

// DaemonPullSight adds to cut what writer, as the proven daemon of its project, still reads: the pull requests of the tasks that
// it runs, and what its own team and its own import sent. For everybody else it is cut alone.
func DaemonPullSight(ctx context.Context, q store.Queryer, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, cut workflowstore.PullCut) (WorkflowPullSight, error) {
	project := writer.CallerProject.Key()
	if !writer.ProvesProjectDaemon(project) {
		return WorkflowPullSight{Cut: cut}, nil
	}
	own := project == workflow.Project
	if own && workflow.Plan == nil {
		cut = cut.ForOwnDaemon()
	}
	held := map[string]bool{}
	for i := range workflow.Attempts {
		attempt := &workflow.Attempts[i]
		if own || !workflow.DaemonHoldsAttempt(project, attempt) {
			continue
		}
		works, err := taskTeamWorks(ctx, q, workflow.Issue, attempt)
		if err != nil {
			return WorkflowPullSight{}, err
		}
		held[attempt.ID] = works
	}
	imported, err := workflow.ReadImportedPulls(ctx, q, project)
	if err != nil {
		return WorkflowPullSight{}, err
	}
	return WorkflowPullSight{Cut: cut.ForImporter(imported).ForTeam(workflow.Attempts, project), Holds: func(attempt *report.TaskAttempt) bool {
		return own || attempt != nil && held[attempt.ID]
	}}, nil
}

func taskTeamWorks(ctx context.Context, q store.Queryer, issue string, attempt *workflowstore.TaskAttempt) (bool, error) {
	if err := taskAttemptTeamCurrent(ctx, q, issue, attempt); err != nil {
		if refusal := (*apicode.Refused)(nil); errors.As(err, &refusal) {
			return false, nil
		}
		return false, err
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = issue
	}
	var stopped bool
	err := q.QueryRow(ctx, `select coalesce((
		select stops_work from (
			select seq, stops_work from workflow_task_issue_lifecycle where issue_key = $1
			union all
			select seq, true from events where issue_key = $1 and
				(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled')
		) lifecycle order by seq desc limit 1
	), false)`, teamIssue).Scan(&stopped)
	return !stopped, err
}

// CutHiddenPulls leaves out each pull request that the reader may not see, with what tells of it. The states stay, which the
// pull request decided too, so this comes after every step that still works one out.
func (answer *IssueWorkflowSnapshot) CutHiddenPulls() {
	cut, holds, own := answer.sight.Cut, answer.sight.Holds, answer.sight.ownDaemon()
	if cut.Empty() {
		return
	}
	whole := answer.TaskWorkflow
	shown := *whole
	shown.TaskWorkflow = cut.Workflow(whole.TaskWorkflow, holds)
	answer.TaskWorkflow = &shown
	if answer.Plan != nil {
		plan := *answer.Plan
		plan.Tasks = slices.Clone(plan.Tasks)
		for i, task := range plan.Tasks {
			held := own || holds != nil && slices.ContainsFunc(whole.Attempts, func(attempt report.TaskAttempt) bool {
				return attempt.Task == task.ID && holds(&attempt)
			})
			plan.Tasks[i] = cut.PlanTask(task, held)
			if cut.ReturnsPlanTask(plan.ID, task) {
				plan.Tasks[i].Repository, plan.Tasks[i].PullRequest = task.Repository, task.PullRequest
			}
		}
		answer.Plan = &plan
	}
	answer.OpeningPullRequest = cut.ResultPull(answer.OpeningPullRequest, own)
	answer.LegacyMergedPulls = slices.DeleteFunc(slices.Clone(answer.LegacyMergedPulls), func(pull workflowstore.LegacyMergedPull) bool {
		return cut.Hidden(pull.Repository, pull.Number)
	})
}
