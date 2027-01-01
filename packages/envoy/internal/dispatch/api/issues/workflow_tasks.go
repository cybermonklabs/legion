package issues

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) getTaskLaunch(w http.ResponseWriter, r *http.Request) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	target, err := core.RunReportTargetOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if access.HidesIssue(r.Context(), target.Issue) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	number, err := runReportLaunchNumber(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	text, err := s.authorizeTaskLaunch(r.Context(), target, number, core.V2Query[report.TaskLaunchQuery](r).Task, writer, r.Header)
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, report.TaskLaunchEligibility{Eligible: true, TaskText: &text})
}

func (s *Server) authorizeTaskLaunch(ctx context.Context, target core.RunReportTarget, number int64, task string, writer core.IssueWriter, headers http.Header) (report.SavedTaskText, error) {
	var text report.SavedTaskText
	pool, err := s.ReadyPool()
	if err != nil {
		return text, err
	}
	ctx = legionkit.TaskDependencyContext(ctx, writer.CallerProject)
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		if err := core.TaskSourceScope(ctx, tx, writer, target.Issue); err != nil {
			return err
		}
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, target.Issue)
		if err != nil {
			return err
		}
		if _, err := authorizeCurrentTaskLaunch(ctx, tx, workflow, target, number, task, writer, headers); err != nil {
			return err
		}
		text, err = workflowstore.ReadTaskTextTimes(ctx, tx, target.Issue, target.Run, number)
		return err
	})
	return text, err
}

// authorizeCurrentTaskLaunch refuses a launch that may not work on task any more, and a caller that is
// neither its worker nor its daemon. It answers whether the launch's inputs are ready, which it
// requires of the daemon alone: a worker still hears of changes while its inputs are not.
func authorizeCurrentTaskLaunch(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, target core.RunReportTarget, number int64,
	task string, writer core.IssueWriter, headers http.Header) (bool, error) {
	attempt := workflow.Attempt(target.Run)
	slot, _ := workflow.MatchTask(task)
	if attempt == nil || slot == nil || attempt.TaskKey != slot.Key {
		return false, legionkit.ErrReportMissing
	}
	latest := attempt.LatestLaunch()
	retainedOutside := workflow.RetainsOutsideLaunch(attempt, number)
	if slot.Attempt != attempt.ID || slot.Cancelled || slot.ClosedAt != nil || !attempt.Current || workflow.RevokedByFold(attempt) || attempt.Report != nil ||
		latest == nil || latest.Number != number || latest.Retired || latest.ScopeEndedAt != nil ||
		!workflow.Open && !workflow.HeldRetro(attempt) && !retainedOutside {
		return false, core.ErrReportStale
	}
	ready := slot.LaunchReady || workflow.RetainedOutsideLaunchReady(attempt, number)
	if err := legionkit.AuthorizeTaskLaunchSession(ctx, tx, target, number, writer, attempt, latest, ready, headers); err != nil {
		return false, err
	}
	if err := legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
		return false, err
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = target.Issue
	}
	return ready, legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, number, teamIssue)
}

type taskLaunchHead struct {
	repository   string
	repositoryID int64
	revision     string
}

func (s *Server) prepareTaskLaunchHead(write *runReportWrite) error {
	input := core.V2Body[report.Binding](write.request)
	if input.TeamRun == "" || input.Revision != "" || input.PullRequest != 0 {
		return nil
	}
	team, err := core.RunReportUUID("team_run", input.TeamRun)
	if err != nil {
		return err
	}
	if _, err := core.RunReportUUID("binding_id", input.BindingID); err != nil {
		return err
	}
	number, err := runReportLaunchNumber(write.request)
	if err != nil {
		return err
	}
	ctx := legionkit.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	repository := ""
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, write.Issue)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := core.TaskSourceScope(ctx, tx, write.writer, write.Issue); err != nil {
			return err
		}
		attempt := workflow.Attempt(write.Run)
		if attempt == nil || attempt.TeamRun != team || !write.writer.ProvesProjectDaemon(attempt.TeamProject) ||
			attempt.Definition.Workspace == nil || *attempt.Definition.Workspace == "issue" ||
			attempt.Definition.PullRequest != 0 {
			return nil
		}
		turn, err := workflow.LaunchTurn(ctx, tx, attempt, number)
		if err != nil || attempt.LatestLaunch() == nil && !turn.First {
			return err
		}
		latest, err := retainedTaskLaunch(ctx, tx, workflow, attempt, turn)
		if err != nil || latest != nil {
			return err
		}
		slot := workflow.Slot(attempt.TaskKey)
		if slot == nil || slot.ReadinessRevision != input.ReadinessRevision || !workflow.LaunchAllowed(attempt) {
			return nil
		}
		if opening, err := taskLaunchOpeningPull(workflow, attempt); opening != nil || err != nil {
			return nil
		}
		if err := legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
			return err
		}
		if err := legionkit.RequireTaskLaunchSourceApproval(ctx, tx, workflow, slot, attempt); err != nil {
			return err
		}
		requested, err := taskLaunchCapabilityRepository(workflow, attempt, input.Repository)
		if err != nil {
			return err
		}
		repository, err = taskLaunchRepository(workflow, workflowstore.PlanTask(attempt.Definition), requested)
		return err
	})
	if err != nil || repository == "" {
		return err
	}
	write.readGitHub = true
	type defaultHeadOf struct{ repository string }
	write.defaultHead, err = core.FirstAnswer(ctx, defaultHeadOf{repository}, func() (taskLaunchHead, error) {
		return s.readTaskLaunchHead(ctx, repository)
	})
	return err
}

func (s *Server) readTaskLaunchHead(ctx context.Context, repository string) (taskLaunchHead, error) {
	owner, name, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return taskLaunchHead{}, core.Errorf(apicode.RunReportInput, "the placement repository must name a GitHub repository")
	}
	client := s.Deps.GitHub
	token, err := client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return taskLaunchHead{}, core.Errorf(apicode.RunReportInput, "cannot read the default branch of %s", repository)
	}
	repo, err := client.Repository(ctx, token, owner, name)
	if err != nil {
		return taskLaunchHead{}, core.Errorf(apicode.RunReportInput, "cannot read the default branch of %s", repository)
	}
	revision, err := client.Branch(ctx, token, owner, name, repo.DefaultBranch)
	if err != nil {
		return taskLaunchHead{}, core.Errorf(apicode.RunReportInput, "cannot read the head of %s's default branch", repository)
	}
	return taskLaunchHead{repository: repository, repositoryID: repo.ID, revision: revision}, nil
}

func taskLaunchOpeningPull(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt) (*report.ResultPullRequest, error) {
	if workflow.Plan == nil || attempt.PlanID != workflow.Plan.ID {
		return nil, nil
	}
	opening, err := workflow.TaskOpeningPull(workflowstore.PlanTask(attempt.Definition))
	if errors.Is(err, workflowstore.ErrTaskStale) {
		return nil, core.ErrReportStale
	}
	return opening, err
}

func mayTakeNewTaskPlace(a *workflowstore.TaskAttempt, turn workflowstore.LaunchTurn) bool {
	latest := a.LatestLaunch()
	return latest == nil || turn.Next &&
		(latest.EndResult == report.CheckoutMismatch ||
			a.Definition.PullRequest > 0 && (workflowstore.GeneratedMerger(a.TaskKey) || workflowstore.IsGeneratedRetro(a)))
}

func retainedTaskLaunch(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, turn workflowstore.LaunchTurn) (*workflowstore.AttemptLaunch, error) {
	latest := a.LatestLaunch()
	if !mayTakeNewTaskPlace(a, turn) || workflow.ConvertedMerger(a) {
		return latest, nil
	}
	if latest == nil {
		return nil, nil
	}
	imported, err := importedTaskWorktreePlacement(ctx, tx, workflow.Issue, a.ID, latest.Placement)
	if err != nil || !imported {
		return nil, err
	}
	return latest, nil
}

func importedTaskWorktreePlacement(ctx context.Context, tx pgx.Tx, issue, attempt string, place *report.Placement) (bool, error) {
	if place == nil || place.Workspace != "worktree" || place.PlaceKey == "" || place.Repository == "" {
		return false, nil
	}
	placement := *place
	placement.RepositoryID, placement.PullID = 0, 0
	var imported bool
	err := tx.QueryRow(ctx, `select exists (
		select from workflow_task_attempts a
		cross join lateral (
			select imported.attempt
			from workflow_task_imports i
			cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) imported(attempt)
			where i.issue_key = a.issue_key
			union all
			select c.contents->'attempt'
			from workflow_task_import_continuations c
			where c.issue_key = a.issue_key and c.run_id = a.id
		) saved(attempt)
		cross join lateral jsonb_array_elements(saved.attempt->'launches') l(launch)
		where a.issue_key = $1 and a.id = $2::uuid and saved.attempt->>'id' = a.id::text
		  and saved.attempt->>'legacy_task' <> '' and (saved.attempt->>'legacy_place')::int > 0
		  and ((l.launch->'placement') - array['repository_id', 'pull_id']) = $3::jsonb
	)`, issue, attempt, placement).Scan(&imported)
	return imported, err
}

func taskLaunchRepository(workflow *workflowstore.TaskWorkflow, task workflowstore.PlanTask, requested string) (string, error) {
	if task.Repository != "" {
		if requested != "" && !strings.EqualFold(requested, task.Repository) {
			return "", core.ErrReportStale
		}
		return strings.ToLower(task.Repository), nil
	}
	if requested == "" && workflow.Repository != nil {
		return strings.ToLower(*workflow.Repository), nil
	}
	return strings.ToLower(requested), nil
}

func taskLaunchCapabilityRepository(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, requested string) (string, error) {
	capability := attempt.Authority.Capability
	if capability == nil {
		return requested, nil
	}
	_, task := workflow.MatchTask(attempt.TaskKey)
	if task == nil || task.TaskKey() != attempt.TaskKey || task.Role != capability.Role ||
		!strings.EqualFold(workflow.TaskSourceRepository(*task), capability.Repository) ||
		requested != "" && !strings.EqualFold(requested, capability.Repository) {
		return "", core.ErrReportStale
	}
	return capability.Repository, nil
}

//carry:part task_launch_binding.go

//carry:part task_reports.go
