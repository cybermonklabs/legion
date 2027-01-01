package issues

import (
	"context"
	"errors"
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
		return nil, core.StaleAt()
	}
	slot := workflow.Slot(a.TaskKey)
	if slot == nil || input.ReadinessRevision != slot.ReadinessRevision {
		return nil, core.StaleAt()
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
	opening, err := taskLaunchOpeningPull(workflow, a)
	if err != nil {
		return nil, err
	}
	placement, err := taskLaunchPlacement(ctx, write.tx, workflow, a, input, turn, opening, write.defaultHead,
		func(pull report.ResultPullRequest) (workflowstore.TaskPullHead, error) {
			return readLockedTaskPullHeadForPull(ctx, write.tx, pull)
		})
	if err != nil {
		return nil, err
	}
	if !workflow.CheckInputRevisionMatches(a, placement) {
		return nil, core.StaleAt()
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
	if workflowstore.GeneratedMerger(a.TaskKey) && mayTakeNewTaskPlace(a, turn) {
		identity, ok := workflow.MergerLaunchPullIdentity(a, placement)
		if !ok {
			return nil, core.StaleAt()
		}
		if identity.Known() {
			current, err := readLockedTaskPullHead(ctx, write.tx, placement.Repository, placement.PullRequest)
			if err != nil {
				return nil, err
			}
			if current.Ambiguous || current.State != "open" || current.Head != placement.Revision ||
				current.InRepository == nil || !*current.InRepository ||
				current.RepositoryID != identity.RepositoryID || current.PullRequestID != identity.PullID {
				return nil, core.StaleAt()
			}
			if a.PreparedPlacement != nil && turn.First &&
				(placement.RepositoryID != identity.RepositoryID || placement.PullID != identity.PullID) {
				return nil, core.StaleAt()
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

type taskPullHeadReader func(pull report.ResultPullRequest) (workflowstore.TaskPullHead, error)

func readLockedTaskPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) (workflowstore.TaskPullHead, error) {
	if err := lockTaskPullHead(ctx, tx, repository, number); err != nil {
		return workflowstore.TaskPullHead{}, err
	}
	return workflowstore.ReadTaskPullHead(ctx, tx, repository, number)
}

func readLockedTaskPullHeadForPull(ctx context.Context, tx pgx.Tx, pull report.ResultPullRequest) (workflowstore.TaskPullHead, error) {
	if pull.RepositoryID == 0 && pull.PullID == 0 {
		return readLockedTaskPullHead(ctx, tx, pull.Repository, pull.Number)
	}
	found, err := workflowstore.ReadTaskPullHeadForPull(ctx, tx, pull)
	if err != nil || found.Repository == "" {
		return found, err
	}
	if err := lockTaskPullHead(ctx, tx, found.Repository, pull.Number); err != nil {
		return workflowstore.TaskPullHead{}, err
	}
	current, err := workflowstore.ReadTaskPullHeadForPull(ctx, tx, pull)
	if err == nil && !strings.EqualFold(current.Repository, found.Repository) {
		return workflowstore.TaskPullHead{}, core.StaleAt()
	}
	return current, err
}

func lockTaskPullHead(ctx context.Context, tx pgx.Tx, repository string, number int) error {
	var locked bool
	err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+store.PullRequestHeadLockKey+`)
		from (values ($2::bigint)) pr(number)`, repository, number).Scan(&locked)
	if err != nil {
		return err
	}
	if !locked {
		var holders string
		_ = tx.QueryRow(ctx, `select coalesce(string_agg(format('pid=%s app=%s state=%s age=%s q=%s', a.pid, a.application_name, a.state,
				clock_timestamp()-a.xact_start, left(regexp_replace(a.query, '\s+', ' ', 'g'), 300)), ' | '), 'none')
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.locktype = 'advisory' and l.granted and l.mode = 'ExclusiveLock' and l.pid <> pg_backend_pid()
				and l.database = (select oid from pg_database where datname = current_database())`).Scan(&holders)
		return core.StaleNote("pull head " + repository + " busy; exclusive advisory holders: " + holders)
	}
	return nil
}
