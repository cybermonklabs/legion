package issues

import (
	"cmp"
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
		if headers.Get("X-Dispatch-Task-Binding") != "" {
			text, err = workflowstore.ReadTaskText(ctx, tx, target.Issue, target.Run, number)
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
	worker := cmp.Or(headers.Get("X-Dispatch-Task-Session"), headers.Get("X-Dispatch-Task-Team"), headers.Get("X-Dispatch-Task-Binding")) == ""
	if worker {
		if err := legionkit.AuthorizeTaskLaunchWorker(ctx, tx, target, number, writer, attempt); err != nil {
			return false, err
		}
	} else if !writer.ProvesProjectDaemon(attempt.TeamProject) {
		return false, core.ErrReportSession
	}
	latest := attempt.LatestLaunch()
	retainedOutside := workflow.RetainsOutsideLaunch(attempt, number)
	if slot.Attempt != attempt.ID || slot.Cancelled || slot.ClosedAt != nil || !attempt.Current || workflow.RevokedByFold(attempt) || attempt.Report != nil ||
		latest == nil || latest.Number != number || latest.Retired || latest.ScopeEndedAt != nil ||
		!workflow.Open && !workflow.HeldRetro(attempt) && !retainedOutside {
		return false, core.ErrReportStale
	}
	ready := slot.LaunchReady || workflow.RetainedOutsideLaunchReady(attempt, number)
	if !worker {
		if err := legionkit.AuthorizeTaskLaunchSession(ctx, tx, target, number, writer, attempt, latest, ready, headers); err != nil {
			return false, err
		}
	}
	if err := legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
		return false, err
	}
	if err := requireBoundNamedMergerPlacement(workflow, attempt, latest.Placement); err != nil {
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

type defaultHeadOf struct{ repository string }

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
			attempt.Definition.Check != nil || attempt.Definition.PullRequest != 0 {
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
		if source := workflow.MergerSource(attempt); source != nil &&
			(workflowstore.ResultPullRequest(source) != nil || unchangedNamedMergerSource(attempt, source)) {
			return nil
		}
		repository, err = taskLaunchRepository(workflow, attempt, requested)
		if err == nil && workflow.Plan != nil && workflow.Plan.MergeMode == workflowstore.ExplicitMerges &&
			taskInputCheckout(attempt, repository) != "" {
			repository = ""
		}
		return err
	})
	if err != nil || repository == "" {
		return err
	}
	write.readGitHub = true
	write.defaultHead, err = core.FirstAnswer(ctx, defaultHeadOf{repository}, func() (taskLaunchHead, error) {
		return s.readTaskLaunchHead(ctx, repository)
	})
	return err
}

func (s *Server) prepareTaskReviewBase(write *runReportWrite) {
	input := core.V2Body[report.Binding](write.request)
	if input.TeamRun == "" || s.Deps.GitHub == nil {
		return
	}
	team, err := core.RunReportUUID("team_run", input.TeamRun)
	if err != nil {
		return
	}
	if _, err := core.RunReportUUID("binding_id", input.BindingID); err != nil {
		return
	}
	number, err := runReportLaunchNumber(write.request)
	if err != nil {
		return
	}
	ctx := legionkit.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	pool, err := s.ReadyPool()
	if err != nil {
		return
	}
	repository := ""
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, write.Issue)
		if err != nil {
			return err
		}
		if err := core.TaskSourceScope(ctx, tx, write.writer, write.Issue); err != nil {
			return err
		}
		a := workflow.Attempt(write.Run)
		if a == nil || a.TeamRun != team || !write.writer.ProvesProjectDaemon(a.TeamProject) || !workflow.LaunchAllowed(a) ||
			!workflow.JoinedProofTask(workflowstore.PlanTask(a.Definition)) {
			return nil
		}
		if latest := a.LatestLaunch(); latest != nil && (!latest.Retired || number <= latest.Number) {
			return nil
		}
		slot := workflow.Slot(a.TaskKey)
		if slot == nil || slot.ReadinessRevision != input.ReadinessRevision {
			return nil
		}
		if err := legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, a); err != nil {
			return err
		}
		if err := legionkit.RequireTaskLaunchSourceApproval(ctx, tx, workflow, slot, a); err != nil {
			return err
		}
		turn, err := workflow.LaunchTurn(ctx, tx, a, number)
		if err != nil || !turn.Next {
			return err
		}
		opening, err := taskLaunchOpeningPull(workflow, a)
		if err != nil {
			return err
		}
		placement, err := taskLaunchPlacement(ctx, tx, workflow, a, input, turn, opening, write.defaultHead,
			func(pull report.ResultPullRequest) (workflowstore.TaskPullHead, error) {
				return workflowstore.ReadTaskPullHeadForPull(ctx, tx, pull)
			})
		if err != nil || placement == nil || placement.Repository == "" {
			return err
		}
		if comparison := workflow.ReviewComparisonSubject(a, placement); comparison != nil && comparison.Base != "" {
			return nil
		}
		var outside bool
		if err := tx.QueryRow(ctx, `select not exists (select from merge_window_repositories where repo = lower($1))`,
			placement.Repository).Scan(&outside); err != nil || !outside {
			return err
		}
		repository = placement.Repository
		return nil
	})
	if err != nil || repository == "" {
		return
	}
	write.readGitHub = true
	head, err := core.FirstAnswer(ctx, defaultHeadOf{repository}, func() (taskLaunchHead, error) {
		return s.readTaskLaunchHead(ctx, repository)
	})
	if err != nil {
		s.Log().Warn("dispatch: task launch: the head of the default branch of a repository outside the merge window could not be read, so the launch has no review base",
			"issue", write.Issue, "run", write.Run, "launch", number, "repository", repository, "error", err)
		return
	}
	write.outsideWindowHead = head
}

func (write *runReportWrite) launchDefaultHead(placement *report.Placement) string {
	head := write.outsideWindowHead
	if placement == nil || head.revision == "" || !strings.EqualFold(head.repository, placement.Repository) {
		return ""
	}
	return head.revision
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

//carry:part task_launch_placement.go

//carry:part task_launch_binding.go

//carry:part task_launch_placement.go

//carry:part task_launch_binding.go

//carry:part task_reports.go
