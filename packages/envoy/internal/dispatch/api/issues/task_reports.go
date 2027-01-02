package issues

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func validateTaskMergeReport(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, slot *workflowstore.TaskSlot, placement *report.Placement, facts report.Facts, live bool) error {
	submitted := facts.PullRequest
	recordedMerge := submitted != nil && submitted.MergeCommit != ""
	generated := attempt.Definition.Role == "merger" && slot != nil && slot.Serves != nil
	converted := workflow.ConvertedMerger(attempt)
	if facts.Verdict == "fail" && (converted || generated && placement.PullRequest != 0) {
		if source := workflow.MergedWork(attempt); source != nil && source.Delivered {
			if !live {
				return core.ErrReportStale
			}
			return validateMergerDefect(ctx, q, workflow, source, placement, facts)
		}
		return legionkit.ValidateMergerReturn(workflow, attempt, placement, facts)
	}
	if !generated && !converted || placement.PullRequest == 0 {
		if recordedMerge {
			return core.Errorf(apicode.RunReportInput, "only a merger reporting its assigned pull request may send merge_commit")
		}
		return nil
	}
	if converted && !recordedMerge {
		return nil
	}
	if !recordedMerge || !commitid.Valid(submitted.MergeCommit) ||
		!strings.EqualFold(submitted.Repository, placement.Repository) || submitted.Number != placement.PullRequest ||
		facts.Verdict != "" || facts.ReturnTo != nil || len(facts.FailedTasks) != 0 {
		return legionkit.ErrMergerReportShape
	}
	pull := workflow.Pull(submitted.Repository, submitted.Number)
	if pull == nil || pull.State == "open" {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not recorded the assigned pull request's merge yet")
	}
	if !pull.Protected || pull.Head != facts.Commit || pull.Merge != submitted.MergeCommit {
		return core.Errorf(apicode.RunReportInput, "the merger report must match the assigned pull request's protected merge")
	}
	source := workflow.MergedWork(attempt)
	if source != nil && workflow.JoinedDeliveryOwed(pull, source.Report) {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not verified the reviewed component content in the assigned protected merge")
	}
	if !workflow.MergerMergeDelivers(attempt, source, pull) {
		return core.ErrReportStale
	}
	return requireProtectedFinalization(ctx, q, workflow.Issue, pull)
}

func requireProtectedFinalization(ctx context.Context, q store.Queryer, issue string, pull *workflowstore.TaskPull) error {
	var attributed bool
	err := q.QueryRow(ctx, `
		select exists(
			select 1 from events where issue_key = $1 and type = $2
			and lower(payload->>'repository') = lower($3)
			and payload @> jsonb_build_object(
				'number', $4::int, 'head', $5::text, 'merge', $6::text,
				'state', 'merged', 'base', $7::text, 'protected', true)
		)`, issue, delivery.FinalizedEventType, pull.Repository, pull.Number, pull.Head, pull.Merge, pull.Base).Scan(&attributed)
	if err != nil {
		return err
	}
	if !attributed {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not recorded protected finalization for this issue and pull request")
	}
	return nil
}

func validateMergerDefect(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow, source *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts) error {
	if facts.PullRequest != nil || facts.ReturnTo != nil {
		return legionkit.ErrMergerReportShape
	}
	pull := workflow.DeliveryPull(source)
	if pull == nil || !pull.Protected || pull.State != "merged" || pull.Merge == "" ||
		!strings.EqualFold(pull.Repository, placement.Repository) || pull.Number != placement.PullRequest ||
		placement.RepositoryID != 0 && pull.RepositoryID != placement.RepositoryID ||
		placement.PullID != 0 && pull.PullID != placement.PullID {
		return core.Errorf(apicode.RunReportConflict, "a merger reports a defect only in the delivery of its assigned pull request")
	}
	if facts.Commit != pull.Head {
		return core.Errorf(apicode.RunReportInput, "a merger's defect report names the merged pull request's head %s", pull.Head)
	}
	return requireProtectedFinalization(ctx, q, workflow.Issue, pull)
}

type taskReportWrite struct {
	core.TaskDecision `dispatch:"private"`
	workflow          *workflowstore.TaskWorkflow
	attempt           *workflowstore.TaskAttempt
	task              workflowstore.PlanTask
	historical        bool
}

func taskReportFor(write *runReportWrite, launch workflowstore.RunLaunch, facts report.Facts) (*taskReportWrite, error) {
	ctx := legionkit.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	a := workflow.Attempt(write.Run)
	if a == nil || launch.Session == "" || launch.Placement == nil || launch.EndResult == report.RepositoryCorrected {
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
	if err := validateTaskMergeReport(ctx, write.tx, workflow, a, slot, launch.Placement, facts, current && !historical); err != nil {
		return nil, err
	}
	var roleType string
	for _, recorded := range a.Launches {
		if recorded.Number == launch.Number && recorded.Session == launch.Session {
			roleType = recorded.RoleType
			break
		}
	}
	task, _ := workflowstore.TaskForLaunch(a, roleType)
	result, err := legionkit.TaskReportDecision(workflow, a, task, launch.Placement, facts, historical, true)
	if err != nil {
		return nil, err
	}
	if !historical && result.Decision == report.TaskPass && facts.Verdict == "pass" && task.ReviewsWork() {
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
	return &taskReportWrite{TaskDecision: result, workflow: workflow, attempt: a, task: task, historical: historical}, nil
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
	if task.Decision == report.TaskWaiting && task.task.Testing() {
		if err := s.noticeUndecidedHistoricalTest(write, task.attempt, receipt, task.Tested.Head, author); err != nil {
			return report.Receipt{}, err
		}
	}
	event, err := s.AppendEvent(ctx, write.tx, model.WorkflowTaskChanged.New(
		core.IssueOwner(write.Issue).Event(author), author, report.TaskChanged{Task: task.attempt.Task}))
	if err != nil {
		return report.Receipt{}, err
	}
	write.events = append(write.events, event)
	return receipt, write.recovery.Bind(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &receipt})
}

func (s *Server) noticeUndecidedHistoricalTest(write *runReportWrite, attempt *workflowstore.TaskAttempt, receipt report.Receipt, head string, author model.Actor) error {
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
	events, err := legionkit.AppendTaskNotices(ctx, write.tx, s.Deps.Events, write.Issue, legionkit.TaskWorkflowActor.After(author), []legionkit.TaskNoticeMessage{{Session: architect, Body: body}})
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
