package issues

import (
	"cmp"
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"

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
	core.WriteJSON(w, http.StatusOK, report.TaskLaunchEligibility{Eligible: true, TaskText: &text})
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
		if taskLaunchOpeningPull(workflow, attempt) != nil {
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

func taskLaunchOpeningPull(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt) *report.ResultPullRequest {
	plan, task := workflow.Plan, workflowstore.PlanTask(attempt.Definition)
	check := task.Testing() || task.Role == "reviewer" || task.Role == "acceptance" || task.Type == "review" || task.Type == "reviewing"
	if plan == nil || plan.Source != "default" || attempt.PlanID != plan.ID || task.Type == "production" || task.Check != nil || !check ||
		slices.ContainsFunc(plan.Tasks, workflowstore.PlanTask.ProducesWork) {
		return nil
	}
	if reference := workflow.OpeningGitHubReference.PullRequest(); reference != nil {
		if task.PullRequest > 0 && task.PullRequest != reference.Number ||
			task.Repository != "" && !strings.EqualFold(task.Repository, reference.Repository) {
			return nil
		}
		return reference
	}
	if task.PullRequest > 0 || task.Repository != "" {
		return nil
	}
	if pull := workflow.OpeningTaskPull(); pull != nil {
		return &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}
	}
	return nil
}

func afterCheckoutMismatch(latest *workflowstore.AttemptLaunch, turn workflowstore.LaunchTurn) bool {
	return latest != nil && latest.EndResult == report.CheckoutMismatch && turn.Next
}

func mayTakeNewTaskPlace(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, turn workflowstore.LaunchTurn) bool {
	latest := a.LatestLaunch()
	if latest == nil {
		return true
	}
	if !turn.Next {
		return false
	}
	if afterCheckoutMismatch(latest, turn) {
		return true
	}
	if source := workflow.MergerSource(a); source != nil && workflowstore.ResultPullRequest(source) != nil {
		return true
	}
	return a.Definition.PullRequest > 0 && (workflowstore.GeneratedMerger(a.TaskKey) ||
		workflowstore.ConvertedMerger(a) || workflowstore.IsGeneratedRetro(a))
}

func endedConvertedMergerPlace(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, turn workflowstore.LaunchTurn) *report.Placement {
	latest := a.LatestLaunch()
	if latest == nil || latest.Placement == nil || latest.Placement.Workspace == "" || latest.Placement.PlaceKey == "" ||
		!workflowstore.ConvertedMerger(a) || !mayTakeNewTaskPlace(workflow, a, turn) {
		return nil
	}
	return latest.Placement
}

func retainedTaskLaunch(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, turn workflowstore.LaunchTurn) (*workflowstore.AttemptLaunch, error) {
	latest := a.LatestLaunch()
	if !mayTakeNewTaskPlace(workflow, a, turn) {
		return latest, nil
	}
	if latest == nil || endedConvertedMergerPlace(workflow, a, turn) != nil {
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
			where i.issue_key = a.issue_key and i.plan_id::text = a.plan_id
			union all
			select c.contents->'attempt'
			from workflow_task_import_continuations c
			where c.issue_key = a.issue_key and c.run_id = a.id and c.contents->>'plan_id' = a.plan_id
		) saved(attempt)
		cross join lateral jsonb_array_elements(saved.attempt->'launches') l(launch)
		where a.issue_key = $1 and a.id = $2::uuid
		  and saved.attempt->>'id' = a.id::text and saved.attempt->>'task' = a.task_id
		  and saved.attempt->>'team_run' = a.team_run::text
		  and saved.attempt->>'legacy_task' <> '' and (saved.attempt->>'legacy_place')::int > 0
		  and ((l.launch->'placement') - array['repository_id', 'pull_id']) = $3::jsonb
	)`, issue, attempt, placement).Scan(&imported)
	return imported, err
}

func taskLaunchRepository(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, requested string) (string, error) {
	if selected := workflow.Plan.TaskByKey(attempt.TaskKey); selected != nil && selected.MergeOf != "" {
		return strings.ToLower(requested), nil
	}
	task := attempt.Definition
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
	_, task := workflow.MatchTask(attempt.TaskKey)
	if capability == nil && (task == nil || task.MergeOf == "") {
		return requested, nil
	}
	if task == nil || task.TaskKey() != attempt.TaskKey {
		return "", core.ErrReportStale
	}
	repository := workflow.TaskSourceRepository(*task)
	if repository == "" || requested != "" && !strings.EqualFold(requested, repository) ||
		capability != nil && (task.Role != capability.Role || !strings.EqualFold(repository, capability.Repository)) {
		return "", core.ErrReportStale
	}
	return repository, nil
}

func requireBoundNamedMergerPlacement(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, placement *report.Placement) error {
	if attempt.Definition.MergeOf == "" {
		return nil
	}
	if capability := attempt.Authority.Capability; capability != nil &&
		(placement == nil || placement.Repository == "" || capability.Role != attempt.Definition.Role ||
			!strings.EqualFold(capability.Repository, placement.Repository)) {
		return core.ErrReportStale
	}
	if source := workflow.MergerSource(attempt); source != nil &&
		unchangedNamedMergerSource(attempt, source) && workflowstore.ResultPullRequest(source) == nil &&
		!matchesUnchangedMergerPlacement(placement, taskReceiptPlacement(source)) {
		return core.ErrReportStale
	}
	return nil
}

func unchangedNamedMergerSource(attempt, source *workflowstore.TaskAttempt) bool {
	return attempt.Definition.MergeOf != "" && source.Report != nil && source.Report.Commit == ""
}

func taskReceiptPlacement(attempt *workflowstore.TaskAttempt) *report.Placement {
	for _, launch := range attempt.Launches {
		if uint64(launch.Number) == attempt.Report.Launch {
			return launch.Placement
		}
	}
	return nil
}

func matchesUnchangedMergerPlacement(placement, source *report.Placement) bool {
	return placement != nil && source != nil && source.Repository != "" &&
		placement.PullRequest == 0 && placement.Revision == source.Revision &&
		strings.EqualFold(placement.Repository, source.Repository)
}

func bindTaskLaunch(write *runReportWrite, input report.Binding, number int64, binding string) (any, error) {
	ctx := legionkit.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	a := workflow.Attempt(write.Run)
	if a == nil {
		return nil, legionkit.ErrReportMissing
	}
	team, err := core.RunReportUUID("team_run", input.TeamRun)
	if err != nil {
		return nil, err
	}
	if !write.writer.ProvesProjectDaemon(a.TeamProject) {
		return nil, legionkit.ErrReportDaemon
	}
	if a.TeamRun != team || !a.Current {
		return nil, core.ErrReportStale
	}
	slot := workflow.Slot(a.TaskKey)
	if slot == nil || input.ReadinessRevision != slot.ReadinessRevision {
		return nil, core.ErrReportStale
	}
	if err := legionkit.RequireCurrentTaskLaunchTeam(ctx, write.tx, workflow, a); err != nil {
		return nil, err
	}
	teamIssue := a.TeamIssue
	if teamIssue == "" {
		teamIssue = write.Issue
	}
	if err := legionkit.RequireUnstoppedTaskLaunch(ctx, write.tx, write.RunReportTarget, number, teamIssue); err != nil {
		return nil, err
	}
	plan := workflow.Plan
	changedPlan := plan != nil && (plan.ID != a.PlanID || plan.Document != nil && plan.Document.Version != a.PlanVersion)
	if !legionkit.HasBoundTaskSession(a, number) || changedPlan {
		if err := legionkit.RequireTaskLaunchSourceApproval(ctx, write.tx, workflow, slot, a); err != nil {
			return nil, err
		}
	}
	if input.Start != 0 || input.Session != "" && !text.IsSessionID(input.Session) ||
		input.AgentKey != "" && !contracts.StepAgentTextHolds(input.AgentKey) {
		return nil, core.Errorf(apicode.RunReportInput, "the task launch has an invalid session, agent, or legacy start ordinal")
	}
	turn, err := workflow.LaunchTurn(ctx, write.tx, a, number)
	if err != nil {
		return nil, err
	}
	opening := taskLaunchOpeningPull(workflow, a)
	placement, err := taskLaunchPlacement(ctx, write.tx, workflow, a, input, turn, opening, write.defaultHead,
		func(repository string, pull int) (workflowstore.TaskPullHead, error) {
			return readLockedTaskPullHead(ctx, write.tx, repository, pull)
		})
	if err != nil {
		return nil, err
	}
	if !workflow.CheckInputRevisionMatches(a, placement) {
		return nil, core.ErrReportStale
	}
	if input.Session != "" {
		if err := requireTaskArchitect(ctx, write.tx, write.Issue, input.Session, a); err != nil {
			return nil, err
		}
	}
	if a.LatestLaunch() == nil && placement.Repository != "" && workflowstore.PlanTask(a.Definition).ProducesWork() {
		if err := write.anchorTaskPlacement(placement); err != nil {
			return nil, err
		}
	}
	placement, err = write.confirmReviewPullPlacement(ctx, workflow, a, turn, placement, opening)
	if err != nil {
		return nil, err
	}
	if latest := a.LatestLaunch(); latest != nil && workflowstore.ConvertedMerger(a) &&
		(latest.Placement == nil || placement.Revision != latest.Placement.Revision) && !workflow.ConvertedMergerHeadApproved(placement) {
		return nil, core.ErrReportStale
	}
	if (workflowstore.GeneratedMerger(a.TaskKey) || workflow.MergerSource(a) != nil) && mayTakeNewTaskPlace(workflow, a, turn) {
		identity, ok := workflow.MergerLaunchPullIdentity(a, placement)
		if !ok {
			return nil, core.ErrReportStale
		}
		if identity.Known() {
			current, err := readLockedTaskPullHead(ctx, write.tx, placement.Repository, placement.PullRequest)
			if err != nil {
				return nil, err
			}
			if current.Ambiguous || current.State != "open" || current.Head != placement.Revision ||
				current.InRepository == nil || !*current.InRepository ||
				current.RepositoryID != identity.RepositoryID || current.PullRequestID != identity.PullID {
				return nil, core.ErrReportStale
			}
			if a.PreparedPlacement != nil && turn.First &&
				(placement.RepositoryID != identity.RepositoryID || placement.PullID != identity.PullID) {
				return nil, core.ErrReportStale
			}
			placement.RepositoryID, placement.PullID = identity.RepositoryID, identity.PullID
		}
	}
	agent := workflowstore.TaskLaunchAgent(input, a.Definition)
	launch := workflowstore.RunLaunch{Run: a.ID, Number: number, BindingID: binding, Session: input.Session, AgentKey: agent,
		Placement: placement, ReadinessRevision: slot.ReadinessRevision,
		DurableReports: core.V2Query[runLaunchBindingQuery](write.request).ReportWriteRoute != nil}
	confirmation, err := workflow.ConfirmTaskLaunch(ctx, write.tx, a, launch, turn, write.review.comparison, write.review.comparisonSupported)
	if err != nil {
		return nil, legionkit.TaskWriteError(err)
	}
	if err := workflow.RecordTaskRoleType(ctx, write.tx, a, number, input.RoleType); err != nil {
		return nil, legionkit.TaskWriteError(err)
	}
	if comparison := confirmation.ReviewComparison; comparison != nil && comparison.PreviousReceipt != "" {
		receipt, err := workflowstore.ReadRunReport(ctx, write.tx, workflow.Issue, a.Previous, comparison.PreviousReceipt)
		if err == nil {
			confirmation.PrecedingReview = &receipt
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	confirmation.TaskText, err = bindTaskText(ctx, write.tx, workflow, a.ID, number, input.TaskText, confirmation)
	if err != nil {
		return nil, err
	}
	return confirmation, nil
}

func (write *runReportWrite) anchorTaskPlacement(placement *report.Placement) error {
	if placement.PullRequest == 0 && placement.RepositoryID > 0 {
		return nil
	}
	ctx := write.request.Context()
	pull := report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	projectID, err := workflowstore.ReadProjectRepositoryID(ctx, write.tx, write.project, placement.Repository)
	if err != nil {
		return err
	}
	if placement.RepositoryID > 0 && projectID > 0 && placement.RepositoryID != projectID {
		return conflictingReportPull(&pull, "the launch's repository ID differs from the project's recorded repository ID")
	}
	repositoryID := cmp.Or(placement.RepositoryID, projectID)
	if pull.Number == 0 {
		placement.RepositoryID = repositoryID
		return nil
	}

	var observed workflowstore.ReportPullIdentity
	switch {
	case placement.RepositoryID == 0 && placement.PullID > 0:
		observed.RepositoryID, err = workflowstore.ReadRepositoryIDByPullID(ctx, write.tx, pull.Number, placement.PullID)
	case repositoryID > 0:
		observed, _, err = workflowstore.ReadReportPullIdentityInRepository(ctx, write.tx, write.Issue,
			pull.Repository, pull.Number, repositoryID, true)
	default:
		observed, err = workflowstore.ReadNamedPullIdentity(ctx, write.tx, write.Issue, pull.Repository, pull.Number)
	}
	if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) {
		return conflictingReportPull(&pull, "Dispatch holds observations of the pull request with different IDs")
	}
	if err != nil {
		return err
	}
	if placement.RepositoryID == 0 && placement.PullID > 0 && observed.RepositoryID == 0 {
		return unconfirmedLaunchPull(pull, "Dispatch has no recorded repository ID for the launch's pull ID")
	}
	if repositoryID > 0 && observed.RepositoryID > 0 && repositoryID != observed.RepositoryID {
		return conflictingReportPull(&pull, "the observed pull ID belongs to a different repository from the one this launch must match")
	}
	if placement.PullID > 0 && observed.PullID > 0 && placement.PullID != observed.PullID {
		return conflictingReportPull(&pull, "Dispatch's observation has a different pull ID from the one this launch must match")
	}
	placement.RepositoryID = cmp.Or(repositoryID, observed.RepositoryID)
	placement.PullID = cmp.Or(placement.PullID, observed.PullID)
	return nil
}

func unconfirmedLaunchPull(pull report.ResultPullRequest, reason string) error {
	return core.Errorf(apicode.RunReportPullIdentityUnavailable,
		"Dispatch cannot confirm the identity of %s#%d yet: %s. A GitHub pull_request webhook (/webhook/github) records both IDs when the pull request is opened or updated. Confirm the launch again.", pull.Repository, pull.Number, reason)
}

func taskLaunchPlacement(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt,
	input report.Binding, turn workflowstore.LaunchTurn, opening *report.ResultPullRequest, defaultHead taskLaunchHead, pullHead taskPullHeadReader) (*report.Placement, error) {
	requested, err := taskLaunchCapabilityRepository(workflow, a, input.Repository)
	if err != nil {
		return nil, err
	}
	if a.Definition.Check != nil {
		delivery := report.CheckDelivery(a.Definition.DependencyInputs)
		if delivery == nil || input.PullRequest != 0 || input.Revision != "" && input.Revision != delivery.Revision ||
			requested != "" && !strings.EqualFold(requested, delivery.Repository) {
			return nil, core.ErrReportStale
		}
		workspace, key := "worktree", workflow.Issue+"/"+a.TaskKey
		if a.Definition.Workspace != nil {
			workspace = *a.Definition.Workspace
			if workspace == "issue" {
				key = workflow.Issue
			}
		}
		return &report.Placement{Workspace: workspace, PlaceKey: key, Repository: delivery.Repository,
			RepositoryID: delivery.RepositoryID, Revision: delivery.Revision, CheckoutRevision: delivery.Revision}, nil
	}
	if opening != nil && !strings.EqualFold(workflow.TaskSourceRepository(workflowstore.PlanTask(a.Definition)), opening.Repository) {
		return nil, core.ErrReportStale
	}
	assigned := opening
	if assigned == nil && a.Definition.PullRequest > 0 {
		assigned = &report.ResultPullRequest{Repository: a.Definition.Repository, Number: a.Definition.PullRequest}
	}
	var unchanged *report.Placement
	source := workflow.MergerSource(a)
	if source != nil {
		assigned = workflowstore.ResultPullRequest(source)
		if assigned != nil {
			if a.Authority.Capability != nil && !strings.EqualFold(requested, assigned.Repository) {
				return nil, core.ErrReportStale
			}
			requested = assigned.Repository
		} else if unchangedNamedMergerSource(a, source) {
			unchanged = taskReceiptPlacement(source)
			if unchanged == nil || !strings.EqualFold(requested, unchanged.Repository) || input.PullRequest != 0 ||
				input.Revision != "" && input.Revision != unchanged.Revision {
				return nil, core.ErrReportStale
			}
			requested, input.Revision = unchanged.Repository, unchanged.Revision
		}
	}
	delivery, merge, production := workflow.ProductionMerge(a)
	if production {
		if delivery == nil || !commitid.Valid(merge) || commitid.Zero(merge) ||
			requested != "" && !strings.EqualFold(requested, delivery.Repository) {
			return nil, core.ErrReportStale
		}
		assigned = &report.ResultPullRequest{Repository: delivery.Repository, Number: delivery.Number,
			RepositoryID: delivery.RepositoryID, PullID: delivery.PullID}
		requested = delivery.Repository
	}
	useInputCheckout := workflow.Plan != nil && workflow.Plan.MergeMode == workflowstore.ExplicitMerges && !production && source == nil
	if a.PreparedPlacement != nil && turn.First {
		if production || assigned == nil || assigned.Number != a.PreparedPlacement.PullRequest ||
			!strings.EqualFold(assigned.Repository, a.PreparedPlacement.Repository) {
			return nil, core.ErrReportStale
		}
		if !assigned.MatchesIdentity(a.PreparedPlacement.RepositoryID, a.PreparedPlacement.PullID) {
			return nil, core.ErrReportStale
		}
		var checkout string
		if useInputCheckout {
			checkout = taskInputCheckout(a, a.PreparedPlacement.Repository)
		}
		return preparedTaskLaunchPlacement(workflow.Issue, a, input, checkout, pullHead)
	}
	input.Repository = requested
	var currentHead string
	if assigned != nil {
		pull := delivery
		if !production {
			pull = workflow.Pull(assigned.Repository, assigned.Number)
		}
		if assigned.RepositoryID != 0 || assigned.PullID != 0 {
			current, err := pullHead(assigned.Repository, assigned.Number)
			if err != nil {
				return nil, err
			}
			if current.Ambiguous || pull == nil || current.Head != pull.Head || current.State != pull.State ||
				current.InRepository == nil || !*current.InRepository ||
				!assigned.MatchesIdentity(pull.RepositoryID, pull.PullID) ||
				!assigned.MatchesIdentity(current.RepositoryID, current.PullRequestID) {
				return nil, core.ErrReportStale
			}
		}
		if pull != nil && strings.EqualFold(pull.HeadRepository, assigned.Repository) &&
			(pull.State == "open" || pull.State == "merged") {
			currentHead = pull.Head
		}
		if production {
			currentHead = merge
		}
	}
	reviewInputs := report.IsReviewTaskRole(a.Definition.Role, a.Definition.Type) &&
		slices.ContainsFunc(a.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attests })
	latest, err := retainedTaskLaunch(ctx, tx, workflow, a, turn)
	if err != nil {
		return nil, err
	}
	if latest != nil {
		p := latest.Placement
		if p == nil || input.Repository != "" && !strings.EqualFold(input.Repository, p.Repository) ||
			input.Revision != "" && input.Revision != p.Revision || input.PullRequest != 0 && input.PullRequest != p.PullRequest ||
			unchanged != nil && !matchesUnchangedMergerPlacement(p, unchanged) {
			return nil, core.ErrReportStale
		}
		active := !latest.Retired && latest.Number == turn.Number && latest.Session != "" && latest.Session == input.Session
		legacyProduction := production && p.RepositoryID == 0 && p.PullID == 0
		if assigned != nil && (p.PullRequest != assigned.Number || !strings.EqualFold(p.Repository, assigned.Repository) ||
			!legacyProduction && !assigned.MatchesIdentity(p.RepositoryID, p.PullID) ||
			(production || !active) && (!commitid.Valid(currentHead) || p.Revision != currentHead)) {
			return nil, core.ErrReportStale
		}
		if afterCheckoutMismatch(latest, turn) && assigned == nil && p.PullRequest > 0 {
			if reviewInputs && workflow.ReviewInputPull(a, p) == nil {
				return nil, core.ErrReportStale
			}
			if !reviewInputs && input.PullRequest != 0 && input.Revision != "" {
				if pull := workflow.Pull(p.Repository, p.PullRequest); pull != nil && p.Revision != pull.Head {
					return nil, core.ErrReportStale
				}
			}
		}
		if legacyProduction && turn.Number > latest.Number {
			placement := *p
			placement.RepositoryID, placement.PullID = assigned.RepositoryID, assigned.PullID
			return &placement, nil
		}
		return p, nil
	}
	workspace, placeKey := "issue", workflow.Issue
	if a.Definition.Workspace != nil && *a.Definition.Workspace != "issue" {
		workspace, placeKey = *a.Definition.Workspace, workflow.Issue+"/"+a.TaskKey
	}
	if ended := endedConvertedMergerPlace(workflow, a, turn); ended != nil {
		workspace, placeKey = ended.Workspace, ended.PlaceKey
	}
	repo := input.Repository
	if !production {
		repo, err = taskLaunchRepository(workflow, a, input.Repository)
		if err != nil {
			return nil, err
		}
	}
	place := &report.Placement{Workspace: workspace, PlaceKey: placeKey, Repository: repo,
		Revision: input.Revision, PullRequest: input.PullRequest}
	if assigned != nil {
		if !strings.EqualFold(place.Repository, assigned.Repository) ||
			input.PullRequest != 0 && input.PullRequest != assigned.Number ||
			!commitid.Valid(currentHead) || input.Revision != "" && input.Revision != currentHead {
			return nil, core.ErrReportStale
		}
		place.Repository, place.PullRequest, place.Revision = strings.ToLower(assigned.Repository), assigned.Number, currentHead
		place.RepositoryID, place.PullID = assigned.RepositoryID, assigned.PullID
	} else if unchanged != nil {
		place.RepositoryID = unchanged.RepositoryID
	} else if reviewInputs {
		pull := workflow.ReviewInputPull(a, place)
		if input.PullRequest != 0 && (pull == nil || input.PullRequest != pull.Number) {
			return nil, core.ErrReportStale
		}
		if pull != nil {
			place.PullRequest, place.Revision = pull.Number, pull.Head
		}
	} else if pull := workflow.Pull(place.Repository, place.PullRequest); pull != nil {
		if place.Revision != "" && place.Revision != pull.Head {
			return nil, core.ErrReportStale
		}
		place.Revision = pull.Head
	}
	if useInputCheckout {
		place.CheckoutRevision = taskInputCheckout(a, place.Repository)
		if place.CheckoutRevision != "" && place.PullRequest == 0 {
			if input.Revision != "" && input.Revision != place.CheckoutRevision {
				return nil, core.ErrReportStale
			}
			place.Revision = place.CheckoutRevision
		}
	}
	if unchanged == nil && workspace != "issue" && place.Revision == "" && defaultHead.repository == place.Repository {
		place.Revision = defaultHead.revision
		place.RepositoryID = defaultHead.repositoryID
	}
	if place.Revision != "" && !commitid.Valid(place.Revision) || place.PullRequest < 0 ||
		place.PullRequest > 0 && place.Repository == "" || workspace != "issue" && (place.Revision == "" || place.Repository == "") {
		return nil, core.Errorf(apicode.RunReportInput, "the placement requires a valid repository, revision and pull request where applicable")
	}
	return place, nil
}

func taskInputCheckout(attempt *workflowstore.TaskAttempt, repository string) string {
	var revision string
	for _, input := range attempt.Definition.DependencyInputs {
		if !strings.EqualFold(input.Repository, repository) || !commitid.Valid(input.Revision) || commitid.Zero(input.Revision) {
			continue
		}
		if revision != "" && revision != input.Revision {
			return ""
		}
		revision = input.Revision
	}
	return revision
}

func preparedTaskLaunchPlacement(issue string, attempt *workflowstore.TaskAttempt,
	input report.Binding, checkout string, pullHead taskPullHeadReader) (*report.Placement, error) {
	prepared := *attempt.PreparedPlacement
	if prepared.CheckoutRevision == "" {
		prepared.CheckoutRevision = checkout
	}
	placement := &prepared
	latest := attempt.LatestLaunch()
	if latest == nil && (input.Repository == "" || input.Revision == "" || input.PullRequest == 0) ||
		input.Repository != "" && !strings.EqualFold(input.Repository, placement.Repository) ||
		input.Revision != "" && input.Revision != placement.Revision ||
		input.PullRequest != 0 && input.PullRequest != placement.PullRequest {
		return nil, core.ErrReportStale
	}
	if latest != nil {
		if len(attempt.Launches) != 1 || latest.Retired || latest.Placement == nil {
			return nil, core.ErrReportStale
		}
		confirmed := *latest.Placement
		if prepared.RepositoryID == 0 {
			confirmed.RepositoryID = 0
		}
		if prepared.PullID == 0 {
			confirmed.PullID = 0
		}
		// A launch confirmed before checkout was recorded keeps its stored placement.
		if attempt.PreparedPlacement.CheckoutRevision == "" && confirmed.CheckoutRevision == "" {
			confirmed.CheckoutRevision = prepared.CheckoutRevision
		}
		if confirmed != prepared {
			return nil, core.ErrReportStale
		}
		placement = latest.Placement
	}
	current, err := pullHead(placement.Repository, placement.PullRequest)
	if err != nil {
		return nil, err
	}
	if current.Repository != "" && (current.Ambiguous || !current.AttributionComplete || current.Issue != issue ||
		!strings.EqualFold(current.Repository, placement.Repository) || current.State != "open" || current.Head != placement.Revision ||
		current.InRepository == nil || !*current.InRepository ||
		!(report.ResultPullRequest{RepositoryID: prepared.RepositoryID, PullID: prepared.PullID}).MatchesIdentity(current.RepositoryID, current.PullRequestID) ||
		current.RepositoryID != 0 && placement.RepositoryID != 0 && placement.RepositoryID != current.RepositoryID ||
		current.PullRequestID != 0 && placement.PullID != 0 && placement.PullID != current.PullRequestID) {
		return nil, core.ErrReportStale
	}
	return placement, nil
}

type taskPullHeadReader func(repository string, pull int) (workflowstore.TaskPullHead, error)

func readLockedTaskPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) (workflowstore.TaskPullHead, error) {
	var locked bool
	err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+store.PullRequestHeadLockKey+`)
		from (values ($2::bigint)) pr(number)`, repository, number).Scan(&locked)
	if err != nil {
		return workflowstore.TaskPullHead{}, err
	}
	if !locked {
		return workflowstore.TaskPullHead{}, core.ErrReportStale
	}
	return workflowstore.ReadTaskPullHead(ctx, tx, repository, number)
}

func validateTaskMergeReport(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts) error {
	submitted := facts.PullRequest
	recordedMerge := submitted != nil && submitted.MergeCommit != ""
	merger := workflow.MergerSource(attempt)
	if merger == nil || placement.PullRequest == 0 {
		if recordedMerge {
			return core.Errorf(apicode.RunReportInput, "only a merger reporting its assigned pull request may send merge_commit")
		}
		if merger != nil && attempt.Definition.MergeOf != "" && (submitted != nil || facts.Commit != "" ||
			merger.Report == nil || merger.Report.Commit != "" || workflowstore.ResultPullRequest(merger) != nil) {
			return core.Errorf(apicode.RunReportInput, "an unchanged merge requires a current unchanged source and no pull request")
		}
		return nil
	}
	if submitted == nil && facts.Verdict == "fail" && facts.ReturnTo == nil {
		return validateMergerReturn(workflow, attempt, placement, facts)
	}
	if !recordedMerge || !commitid.Valid(submitted.MergeCommit) ||
		!strings.EqualFold(submitted.Repository, placement.Repository) || submitted.Number != placement.PullRequest ||
		facts.Verdict != "" || facts.ReturnTo != nil || len(facts.FailedTasks) != 0 {
		return core.Errorf(apicode.RunReportInput, "a merger report requires the head and merge commit of its assigned pull request, "+
			"or returns the work it merges with a failed verdict, its head and no pull_request")
	}
	pull := workflow.Pull(submitted.Repository, submitted.Number)
	if pull == nil || pull.State == "open" {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not recorded the assigned pull request's merge yet")
	}
	if !pull.Protected || pull.Head != facts.Commit || pull.Merge != submitted.MergeCommit {
		return core.Errorf(apicode.RunReportInput, "the merger report must match the assigned pull request's protected merge")
	}
	if workflow.JoinedDeliveryOwed(pull, merger.Report) {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not verified the reviewed component content in the assigned protected merge")
	}
	source := workflow.TaskResultAttempt(workflow.Slot(merger.TaskKey))
	if source != merger || !source.Delivered || workflow.ReportedPull(source) != pull {
		return core.ErrReportStale
	}
	revision, err := workflow.MergerFinalization(ctx, q, attempt)
	if err != nil {
		return err
	}
	if revision != submitted.MergeCommit {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not recorded protected finalization for this issue and pull request")
	}
	return nil
}

// validateMergerReturn accepts a bound merger's return for a required check failure or an
// unresolved conflict at the assigned open pull's unchanged head and current base (R13, R23).
func validateMergerReturn(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts) error {
	source, pull, failed := workflow.MergerReturnChecks(attempt)
	if source == nil || source.Report == nil || !source.Current || source.Delivered || source.Decision != report.TaskPass {
		return core.Errorf(apicode.RunReportConflict, "the work this merger merges is no longer current and passing, so it has no unmerged work to return")
	}
	if pull == nil || pull.State != "open" || !strings.EqualFold(pull.Repository, placement.Repository) || pull.Number != placement.PullRequest {
		return core.Errorf(apicode.RunReportConflict, "a merger returns only the unmerged work of its assigned open pull request")
	}
	if facts.Commit != pull.Head {
		return core.Errorf(apicode.RunReportInput, "a merger's return names the assigned pull request's head %s", pull.Head)
	}
	if len(facts.FailedTasks) > 1 || len(facts.FailedTasks) == 1 && facts.FailedTasks[0] != source.Task && facts.FailedTasks[0] != source.TaskKey {
		return core.Errorf(apicode.RunReportInput, "a merger's return names no task other than the one it merges, %s", source.TaskKey)
	}
	if source.Report.Commit != pull.Head {
		return core.Errorf(apicode.RunReportConflict, "the assigned head %s is not the merged work's head %s, so the merger repairs what its base merge changed", pull.Head, source.Report.Commit)
	}
	if len(failed) == 0 && !workflow.MergerHasCurrentConflict(source, pull, placement) {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has recorded no required check that failed at %s; "+
			"a merger reports an incidental defect without returning work", pull.Head)
	}
	return nil
}

type taskReportWrite struct {
	core.TaskDecision `dispatch:"private"`
	workflow          *workflowstore.TaskWorkflow
	attempt           *workflowstore.TaskAttempt
	historical        bool
}

func taskReportFor(write *runReportWrite, launch workflowstore.RunLaunch, facts report.Facts) (*taskReportWrite, error) {
	ctx := legionkit.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	a := workflow.Attempt(write.Run)
	if a == nil || launch.Session == "" || launch.Placement == nil {
		return nil, core.ErrReportStale
	}
	slot := workflow.Slot(a.TaskKey)
	latest := a.LatestLaunch()
	current := a.Current && latest != nil && latest.Number == launch.Number
	retainedOutside := workflow.RetainsOutsideLaunch(a, launch.Number)
	historical := workflow.RevokedByFold(a) || launch.Retired || !workflow.Open && !(current && workflow.HeldRetro(a)) && !retainedOutside ||
		slot != nil && (slot.ClosedAt != nil || slot.Cancelled)
	if !historical && current && !retainedOutside {
		teamIssue := a.TeamIssue
		if teamIssue == "" {
			teamIssue = write.Issue
		}
		switch err := legionkit.RequireUnstoppedTaskLaunch(ctx, write.tx, core.RunReportTarget{Issue: write.Issue, Run: write.Run}, launch.Number, teamIssue); {
		case errors.Is(err, core.ErrReportStale):
			historical = true
		case err != nil:
			return nil, err
		}
	}
	if !historical && !current {
		return nil, core.ErrReportStale
	}
	if !historical {
		if err := requireTaskReportTeam(ctx, write.tx, workflow, a, slot); err != nil {
			return nil, err
		}
		if retainedOutside {
			target := core.RunReportTarget{Issue: write.Issue, Run: write.Run}
			if err := legionkit.RequireUnstoppedTaskLaunch(ctx, write.tx, target, launch.Number, a.TeamIssue); err != nil {
				return nil, err
			}
		}
		if err := requireTaskArchitect(ctx, write.tx, write.Issue, launch.Session, a); err != nil {
			return nil, err
		}
		if err := requireBoundNamedMergerPlacement(workflow, a, launch.Placement); err != nil {
			return nil, err
		}
	}
	if refused := report.ValidateRating(a.Definition.Role == "retro", facts); refused != nil {
		return nil, core.Errorf(apicode.RunReportInput, "%s", refused.Message)
	}
	if strings.TrimSpace(facts.Summary) == "" {
		return nil, core.Errorf(apicode.RunReportInput, "summary is required")
	}
	role := a.Definition.Role
	phase := report.HandoffPhase(role)
	if facts.Body == "" && phase != "" && role != "joiner" || facts.Body != "" && phase == "" {
		return nil, core.Errorf(apicode.RunReportInput, "the task report's handoff body does not match its role")
	}
	if facts.Body != "" {
		if refusal := report.ValidateBody(facts.Body); refusal != nil {
			return nil, core.Errorf(apicode.RunReportInput, "%s", refusal.Message)
		}
	}
	if err := validateTaskMergeReport(ctx, write.tx, workflow, a, launch.Placement, facts); err != nil {
		return nil, err
	}
	result, err := legionkit.TaskReportDecision(workflow, a, launch.Placement, facts, historical, true)
	if err != nil {
		return nil, err
	}
	if !historical && result.Decision == report.TaskPass && facts.Verdict == "pass" && workflowstore.PlanTask(a.Definition).ReviewsWork() {
		pending, err := workflow.ReviewChecksPending(ctx, write.tx, a, launch.Placement, facts.Commit, core.ReadReviewCIEvidence)
		if err != nil {
			return nil, err
		}
		if pending {
			result.Decision = report.TaskWaiting
		} else {
			result.Serial = workflow.DecidedCheckSerial(a, launch.Placement, facts.Commit)
		}
	}
	return &taskReportWrite{TaskDecision: result, workflow: workflow, attempt: a, historical: historical}, nil
}

// The original worker may report after its native planning grant passes to
// an outside holder. Architect decisions, takes, and launches still need
// current authority.
func requireTaskReportTeam(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, slot *workflowstore.TaskSlot) error {
	if attempt.TeamIssue == workflow.Issue && attempt.TeamProject == workflow.Project &&
		attempt.TaskKey != workflowstore.PlanningTaskKey &&
		attempt.Definition.Role != "acceptance" && attempt.Definition.Agent != "owner" && slot != nil &&
		slot.Attempt == attempt.ID && slot.TeamRun == attempt.TeamRun && workflow.PlanCustody != nil &&
		workflow.PlanCustody.ClosedAt == nil && !workflow.PlanCustody.Cancelled {
		original := workflow.Attempt(attempt.Authority.TeamPlanAttempt)
		manager := workflow.Attempt(workflow.PlanCustody.Attempt)
		if original != nil && !original.Current && original.TaskKey == workflowstore.PlanningTaskKey &&
			original.TeamIssue == "" && original.TeamProject == attempt.TeamProject && original.TeamRun == attempt.TeamRun &&
			manager != nil && manager.Current && manager.TaskKey == workflowstore.PlanningTaskKey &&
			manager.Previous == original.ID &&
			manager.TeamIssue != "" && manager.TeamIssue != workflow.Issue {
			return core.RequireActiveTaskIssue(ctx, tx, workflow.Issue)
		}
	}
	return legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt)
}

// historicalTaskReport keeps a late report as authored evidence. A historical report records no
// delivered defect and changes no standing or failure round; an inconclusive tester report only
// tells the architect.
func (s *Server) historicalTaskReport(write *runReportWrite, launch workflowstore.RunLaunch, input report.Submission, task *taskReportWrite, afterReceipt string, author model.Actor) (report.Receipt, error) {
	ctx := write.request.Context()
	if existing := task.attempt.Report; existing != nil && existing.Launch == input.Launch {
		return report.Receipt{}, ErrReportHeld
	}
	receipt := report.Receipt{Issue: write.Issue, Run: write.Run, Launch: input.Launch, Session: launch.Session, Status: report.Historical, Notice: task.Notice, Facts: input.Facts}
	id, err := workflowstore.InsertHistoricalRunReport(ctx, write.tx, receipt, afterReceipt)
	if err != nil {
		return report.Receipt{}, err
	}
	receipt.ID = id
	if task.Decision == report.TaskWaiting && workflowstore.PlanTask(task.attempt.Definition).Testing() {
		if err := s.noticeUndecidedHistoricalTest(write, task.attempt, receipt, task.Tested.Head); err != nil {
			return report.Receipt{}, err
		}
	}
	event, err := s.AppendEvent(ctx, write.tx, model.WorkflowTaskChanged.New(
		core.IssueOwner(write.Issue).Event(author), author, report.TaskChanged{Task: task.attempt.Task}))
	if err != nil {
		return report.Receipt{}, err
	}
	write.events = append(write.events, event)
	return receipt, core.BindRequestKeyRecovery(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &receipt})
}

func (s *Server) noticeUndecidedHistoricalTest(write *runReportWrite, attempt *workflowstore.TaskAttempt, receipt report.Receipt, head string) error {
	ctx := write.request.Context()
	architect, err := core.CurrentTaskArchitect(ctx, write.tx, write.Issue)
	if err != nil || architect == "" {
		return err
	}
	reason := "the report and launch identify no tested revision"
	if head != "" {
		reason = fmt.Sprintf("the applicable check states at revision `%s` were inconclusive", head)
	}
	body := fmt.Sprintf("Dispatch kept tester report `%s` for task `%s` as history because %s. Dispatch will leave this report undecided.", receipt.ID, attempt.Task, reason)
	events, err := legionkit.AppendTaskNotices(ctx, write.tx, s.Deps.Events, write.Issue, []legionkit.TaskNoticeMessage{{Session: architect, Body: body}})
	write.events = append(write.events, events...)
	return err
}

func requireTaskArchitect(ctx context.Context, q store.Queryer, issue, session string, attempt *workflowstore.TaskAttempt) error {
	if attempt.Definition.Role != workflowstore.RoleAcceptance && attempt.Definition.Agent != "owner" {
		return nil
	}
	if attempt.TeamIssue != "" {
		issue = attempt.TeamIssue
	}
	assigned, err := core.CurrentTaskArchitect(ctx, q, issue)
	if err != nil {
		return err
	}
	if session != assigned {
		return core.Errorf(apicode.RunReportForbidden, "this task belongs to the issue's assigned architect")
	}
	return nil
}
