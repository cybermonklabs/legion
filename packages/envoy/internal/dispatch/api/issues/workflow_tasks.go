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

// prepareTaskLaunchHead reads the head of the default branch of a first launch's repository from
// GitHub, before the binding transaction, in two cases. A task in its own workspace that the
// binding gives no revision or pull request starts there (taskLaunchPlacement); a failed check or
// read refuses the launch. A task whose work another task takes in (it produces work and does not
// merge separately), in a repository that the merge window does not read, takes that head as its
// review base (workflowstore.RunLaunch.DefaultHead), where the window's base_sha is its base
// otherwise: a joined component passes only against the base it was reviewed on. For that base
// alone, a failed check leaves the refusal to the binding transaction, and a failed read leaves the
// launch with no review base, as before; the launch goes on.
func (s *Server) prepareTaskLaunchHead(write *runReportWrite) error {
	input := core.V2Body[report.Binding](write.request)
	if input.TeamRun == "" {
		return nil
	}
	startsAtHead := input.Revision == "" && input.PullRequest == 0
	strict := startsAtHead
	judge := func(err error) error {
		if strict {
			return err
		}
		return nil
	}
	team, err := core.RunReportUUID("team_run", input.TeamRun)
	if err != nil {
		return judge(err)
	}
	if _, err := core.RunReportUUID("binding_id", input.BindingID); err != nil {
		return judge(err)
	}
	number, err := runReportLaunchNumber(write.request)
	if err != nil {
		return judge(err)
	}
	ctx := legionkit.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	pool, err := s.ReadyPool()
	if err != nil {
		return judge(err)
	}
	repository, startsThere, reviewBase := "", false, false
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
		if attempt == nil || attempt.TeamRun != team || !write.writer.ProvesProjectDaemon(attempt.TeamProject) {
			return nil
		}
		startsThere = startsAtHead && attempt.Definition.Workspace != nil && *attempt.Definition.Workspace != "issue" &&
			attempt.Definition.PullRequest == 0
		strict = startsThere
		task := workflowstore.PlanTask(attempt.Definition)
		joinedInto := workflow.Plan != nil && task.ProducesWork() && !workflow.SeparatelyMerges(task)
		if !startsThere && !joinedInto {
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
		repository, err = taskLaunchRepository(workflow, task, requested)
		if err != nil || repository == "" || !joinedInto {
			return err
		}
		err = tx.QueryRow(ctx, `select not exists (select from merge_window_repositories where repo = lower($1))`,
			repository).Scan(&reviewBase)
		if !startsThere && (err != nil || !reviewBase) {
			repository = ""
		}
		return err
	})
	if err != nil || repository == "" {
		return judge(err)
	}
	write.readGitHub = true
	type defaultHeadOf struct{ repository string }
	head, err := core.FirstAnswer(ctx, defaultHeadOf{repository}, func() (taskLaunchHead, error) {
		return s.readTaskLaunchHead(ctx, repository)
	})
	if startsThere {
		write.defaultHead = head
	}
	if err != nil && !startsThere {
		s.Log().Warn("dispatch: task launch: the head of the default branch of a repository outside the merge window could not be read, so the launch has no review base",
			"issue", write.Issue, "run", write.Run, "launch", number, "repository", repository, "error", err)
	}
	if err == nil && reviewBase {
		write.outsideWindowHead = head
	}
	return judge(err)
}

// launchDefaultHead is the head of placement's default branch that prepareTaskLaunchHead read from
// GitHub as a review base before the binding transaction, or "" where it read none. ConfirmTaskLaunch
// takes it as the launch's review base only where neither the pull request nor the merge window
// gives one.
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
