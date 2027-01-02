package issues

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) bindTaskLaunch(write *runReportWrite, input report.Binding, number int64, binding string) (any, error) {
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
	route := core.V2Query[runLaunchBindingQuery](write.request).ReportWriteRoute
	keyRequired := route != nil && *route == report.WorkerKeyWriteRoute
	if keyRequired && input.WorkerKey == nil {
		return nil, core.Errorf(apicode.RunReportInput, "this confirmation requires a task worker key")
	}
	if input.WorkerKey != nil {
		thumbprint, err := base64.RawURLEncoding.Strict().DecodeString(*input.WorkerKey)
		if err != nil || len(thumbprint) != 32 || len(*input.WorkerKey) != 43 || input.Session == "" {
			return nil, core.Errorf(apicode.RunReportInput, "a task launch's worker key requires a session and a valid thumbprint")
		}
	}
	turn, err := workflow.LaunchTurn(ctx, write.tx, a, number)
	if err != nil {
		return nil, err
	}
	opening, err := taskLaunchOpeningPull(workflow, a)
	if err != nil {
		return nil, err
	}
	placement, err := taskLaunchPlacement(ctx, write.tx, workflow, a, input, turn, opening, write.defaultHead,
		func(pull report.ResultPullRequest) (workflowstore.TaskPullHead, error) {
			if prior := write.review.assignedPlacement; prior != nil &&
				(pull.Number != prior.PullRequest || !pull.MatchesIdentity(prior.RepositoryID, prior.PullID)) {
				return workflowstore.TaskPullHead{}, conflictingReportPull(&pull, "the assigned pull identity changed during launch preparation")
			}
			return readLockedTaskPullHeadForPull(ctx, write.tx, pull)
		})
	if err != nil {
		return nil, err
	}
	task, _ := workflowstore.TaskForLaunch(a, input.RoleType)
	if !workflow.CheckInputRevisionMatches(a, placement, task) {
		return nil, core.ErrReportStale
	}
	if input.Session != "" {
		if err := requireTaskArchitect(ctx, write.tx, write.Issue, input.Session, a); err != nil {
			return nil, err
		}
	}
	mergePull := placement.PullRequest > 0 && task.Merges != nil && *task.Merges
	if a.LatestLaunch() == nil && placement.Repository != "" && (task.ProducesWork() || mergePull) {
		if err := write.anchorTaskPlacement(placement); err != nil {
			return nil, err
		}
	}
	placement, err = write.confirmReviewPullPlacement(ctx, workflow, a, turn, placement, opening)
	if err != nil {
		return nil, err
	}
	if workflowstore.GeneratedMerger(a.TaskKey) && mayTakeNewTaskPlace(a, turn) {
		identity, ok := workflow.MergerLaunchPullIdentity(a, placement)
		if !ok {
			return nil, core.ErrReportStale
		}
		if identity.Known() {
			current, err := readLockedTaskPullHeadForPull(ctx, write.tx, report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest})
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
		Placement: placement, ReadinessRevision: slot.ReadinessRevision, DefaultHead: write.launchDefaultHead(placement), WorkerKey: input.WorkerKey,
		DurableReports: route != nil, RequireWorkerKey: keyRequired}
	if workflow.LaunchNeedsAssignedChecker(a, task, launch) {
		// Check the exact binding, but commit only the notice when the launch is refused.
		probe, err := write.tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		_, err = workflow.ConfirmTaskLaunch(ctx, probe, a, launch, turn, write.review.comparison, write.review.comparisonSupported)
		if rollbackErr := probe.Rollback(ctx); rollbackErr != nil {
			return nil, errors.Join(err, rollbackErr)
		}
		if err != nil {
			return nil, legionkit.TaskWriteError(err)
		}
		return s.refuseUncheckedTaskLaunch(ctx, write, a.ID, slot.ID)
	}
	confirmation, err := workflow.ConfirmTaskLaunch(ctx, write.tx, a, launch, turn, write.review.comparison, write.review.comparisonSupported)
	if err != nil {
		return nil, legionkit.TaskWriteError(err)
	}
	if input.Session != "" && !legionkit.HasBoundTaskSession(a, number) && workflow.StandaloneTestingBasis(a, placement) {
		if _, err := write.tx.Exec(ctx, `select check_states_owe($1)`, write.Issue); err != nil {
			return nil, err
		}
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

func (s *Server) refuseUncheckedTaskLaunch(ctx context.Context, write *runReportWrite, attempt, task string) (any, error) {
	reason := fmt.Sprintf("Cannot launch task %s: no task checks %s. Add a task whose attests names %s.", task, task, task)
	refused := runReportRefusal{code: apicode.RunReportConflict, message: reason}
	holder, err := core.ReadTaskPlanHolder(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	issue := write.Issue
	if holder.Recorded {
		if !holder.Current {
			return refused, nil
		}
		issue = holder.TeamIssue
	}
	architect, err := core.CurrentTaskArchitect(ctx, write.tx, issue)
	if err != nil || architect == "" {
		return refused, err
	}
	key := "task-launch-check:" + attempt + ":" + architect
	var sent bool
	if err := write.tx.QueryRow(ctx, `select exists(select 1 from delivery_intents where dedupe_id = $1)`, key).Scan(&sent); err != nil || sent {
		return refused, err
	}
	notices := []legionkit.TaskNoticeMessage{{Session: architect, Body: reason, DedupeID: key}}
	write.events, err = legionkit.AppendTaskNotices(ctx, write.tx, s.Deps.Events, write.Issue,
		legionkit.TaskWorkflowActor.After(write.writer.Actor), notices)
	return refused, err
}

type taskPullHeadReader func(pull report.ResultPullRequest) (workflowstore.TaskPullHead, error)

func readLockedTaskPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) (workflowstore.TaskPullHead, error) {
	if err := lockTaskPullHead(ctx, tx, repository, number); err != nil {
		return workflowstore.TaskPullHead{}, err
	}
	return workflowstore.ReadTaskPullHead(ctx, tx, repository, number)
}

func readLockedTaskPullHeadForPull(ctx context.Context, tx pgx.Tx, pull report.ResultPullRequest) (workflowstore.TaskPullHead, error) {
	if pull.RepositoryID == 0 && pull.PullID == 0 {
		if err := lockTaskLaunchPullHead(ctx, tx, pull.Repository, pull.Number); err != nil {
			return workflowstore.TaskPullHead{}, err
		}
		return workflowstore.ReadTaskPullHead(ctx, tx, pull.Repository, pull.Number)
	}
	found, err := workflowstore.ReadTaskPullHeadForPull(ctx, tx, pull)
	if err != nil || found.Repository == "" {
		return found, err
	}
	if err := lockTaskLaunchPullHead(ctx, tx, found.Repository, pull.Number); err != nil {
		return workflowstore.TaskPullHead{}, err
	}
	current, err := workflowstore.ReadTaskPullHeadForPull(ctx, tx, pull)
	if err == nil && current.Repository != "" && !strings.EqualFold(current.Repository, found.Repository) {
		return workflowstore.TaskPullHead{}, taskLaunchPullLockUnavailable()
	}
	return current, err
}

func lockTaskPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) error {
	locked, err := tryLockTaskPullHead(ctx, tx, repository, number)
	if err == nil && !locked {
		return core.ErrReportStale
	}
	return err
}

func lockTaskLaunchPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) error {
	locked, err := tryLockTaskPullHead(ctx, tx, repository, number)
	if err == nil && !locked {
		return taskLaunchPullLockUnavailable()
	}
	return err
}

func taskLaunchPullLockUnavailable() error {
	return core.Errorf(apicode.RunReportPullIdentityUnavailable,
		"Dispatch could not lock the current pull request observation. Confirm the launch again.")
}

func tryLockTaskPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) (bool, error) {
	var locked bool
	err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+store.PullRequestHeadLockKey+`)
		from (values ($2::bigint)) pr(number)`, repository, number).Scan(&locked)
	return locked, err
}
