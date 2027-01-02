package legion

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/workflow/import", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: "Convert the issue's earlier daemon work under one import identity. The issue's daemon supplies its exact plan, attempts, launches, reports and pending work. An identical retry returns the saved import. A different import cannot replace converted work.",
		Handler:     (&Server{Server: s}).importTaskWorkflow, Resource: "workflow-import", Kind: routing.KindItem,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: workflowstore.TaskWorkflowImport{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: workflowstore.TaskWorkflowImportReceipt{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		NoCommand: "program-only:workflow-import",
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportConflictRefusal, issues.GraphMovedRefusal, apicode.Refusal{Condition: apicode.PlanInputInvalid, Code: apicode.PlanInput},
			core.ProjectNotCoveredRefusal)...),
	}
})

func (s *Server) importTaskWorkflow(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[workflowstore.TaskWorkflowImport](r)
	var dependencies issuekit.PlanDependencies
	var lock func(context.Context, pgx.Tx, core.IssueWriter, string) error
	if len(input.Plan.Tasks) != 0 {
		lock = func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, project string) error {
			dependencies = issuekit.PlanDependencies{}
			if !writer.ProvesProjectDaemon(project) {
				return nil
			}
			imported, err := workflowstore.HasTaskImport(ctx, tx, r.PathValue("key"))
			if err != nil || imported {
				return err
			}
			dependencies, err = issuekit.Of(s.Server).LockPlanDependencies(ctx, tx, issuekit.PlanLock{
				Caller: writer.CallerProject, Plan: workflowstore.ImportedPlan(r.PathValue("key"), input.Plan),
			})
			return err
		}
	}
	var unread []string
	s.mutateTaskGraph(w, r, false, lock, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, _ string) (any, bool, error) {
		if !writer.ProvesProjectDaemon(workflow.Project) {
			return nil, false, legionkit.ErrReportDaemon
		}
		var err error
		if input.ID, err = core.RunReportUUID("import_id", input.ID); err != nil {
			return nil, false, err
		}
		if input.Plan.ID != "" {
			if input.Plan.ID, err = core.RunReportUUID("plan.id", input.Plan.ID); err != nil {
				return nil, false, err
			}
		}
		for i := range input.Attempts {
			attempt := &input.Attempts[i]
			if attempt.ID, err = core.RunReportUUID("attempt.id", attempt.ID); err != nil {
				return nil, false, err
			}
			if attempt.TeamRun, err = core.RunReportUUID("attempt.team_run", attempt.TeamRun); err != nil {
				return nil, false, err
			}
		}
		answer, changed, err := workflow.Import(ctx, tx, input, writer.Actor, s.Clock().Now())
		if errors.Is(err, workflowstore.ErrPlanInput) {
			return nil, false, core.Errorf(apicode.PlanInput, "%s", err)
		}
		if err != nil {
			return answer, changed, err
		}
		if unread, err = workflowstore.ImportedPullsToRead(ctx, tx, workflow.Issue); err != nil || !changed {
			return answer, changed, err
		}
		if lock != nil {
			if dependencies.Trees == nil {
				return nil, false, fmt.Errorf("the workflow import of %s writes a plan, and its write holds no issue tree", workflow.Issue)
			}
			if err := checkImportedTaskPlanDependencies(ctx, tx, writer.CallerProject, workflow, dependencies); err != nil {
				return nil, false, err
			}
		}
		var declared []model.Event
		if input.PersonWait != nil {
			if declared, err = s.importTaskPersonWait(ctx, tx, workflow.Issue, *input.PersonWait); err != nil {
				return nil, false, err
			}
		}
		notices, err := settleImportedRunReports(ctx, tx, s.Deps.Events, workflow.Issue, input.Attempts)
		return taskAnswerWithEvents{answer: answer, Events: append(declared, notices...)}, true, err
	})
	if len(unread) == 0 {
		return
	}
	if err := s.Deps.Attributor.LeaveLinkedHeadsUnread(context.WithoutCancel(r.Context()), s.Deps.Store.Pool, unread); err != nil {
		slog.Warn("dispatch: leave the merged pull requests of an import unread", "issue", r.PathValue("key"), "error", err)
	}
}

func checkImportedTaskPlanDependencies(ctx context.Context, tx pgx.Tx, caller core.ProjectTie, workflow *workflowstore.TaskWorkflow, dependencies issuekit.PlanDependencies) error {
	written, err := workflowstore.NewestPlan(ctx, tx, workflow.Issue)
	if err != nil || written == nil {
		return err
	}
	if dependencies.Refusal != nil {
		return dependencies.Refusal
	}
	candidate := *written
	candidate.Tasks = slices.Clone(written.Tasks)
	for i := range candidate.Tasks {
		candidate.Tasks[i].QualifiedNeeds = nil
	}
	if err := issuekit.PreparePlanDependencies(ctx, tx, caller, workflow.Plan, &candidate); err != nil {
		return err
	}
	var issues []string
	for _, task := range candidate.Tasks {
		for _, input := range task.DependencyInputs {
			issues = append(issues, input.Issue)
		}
	}
	slices.Sort(issues)
	visible, err := core.IssuesVisibleTo(ctx, tx, caller, slices.Compact(issues))
	if err != nil {
		return err
	}
	for i, task := range candidate.Tasks {
		for _, input := range task.DependencyInputs {
			if !visible[input.Issue] {
				return core.Errorf(apicode.PlanInput, "task %s holds a dependency result of missing or inaccessible issue %s", task.ID, input.Issue)
			}
		}
		if !slices.Equal(task.QualifiedNeeds, written.Tasks[i].QualifiedNeeds) {
			return core.Errorf(apicode.PlanInput, "task %s's imported dependencies differ from the selected plan references", task.ID)
		}
	}
	return issuekit.AssertPlanDependencyGraph(ctx, tx, dependencies.Trees, &candidate)
}

func (s *Server) importTaskPersonWait(ctx context.Context, tx pgx.Tx, issue string, wait workflowstore.TaskImportPersonWait) ([]model.Event, error) {
	id, err := core.RunReportUUID("person_wait.id", wait.ID)
	if err != nil {
		return nil, err
	}
	askID, err := core.RunReportUUID("person_wait.ask_id", wait.AskID)
	if err != nil {
		return nil, err
	}
	ask, err := readWorkflowAsk(ctx, tx, issue, askID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if wait.AskRevision < 1 || wait.AskRevision > ask.Revision {
		return nil, workflowstore.ErrTaskStale
	}
	var exists bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from workflow_people_waits
		where issue_key = $1 and ask_id = $2::uuid and ask_revision = $3)`, issue, askID, wait.AskRevision).Scan(&exists); err != nil || exists {
		return nil, err
	}
	event, err := s.AppendEvent(ctx, tx, model.WorkflowWaitDeclared.New(core.IssueOwner(issue).Event(ask.Author), ask.Author,
		model.WorkflowWaitDeclaredEventPayload{WaitID: id, AskID: askID, AskRevision: wait.AskRevision}))
	if err != nil {
		return nil, err
	}
	wait.AskID = askID
	if _, err := workflowstore.InsertWorkflowWait(ctx, tx, issue, id, wait.WorkflowWaitDeclaration, event.ID); err != nil {
		return nil, err
	}
	return []model.Event{event}, nil
}

func settleImportedRunReports(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, imported []workflowstore.TaskImportAttempt) ([]model.Event, error) {
	if len(imported) == 0 {
		return nil, nil
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	before, failed, waiting := workflow.TaskNoticeBasis(), false, false
	type importedReturn struct{ attempt, finding string }
	var returns []importedReturn
	for _, converted := range imported {
		attempt := workflow.Attempt(converted.ID)
		if converted.LegacyReviewID != 0 {
			if err := settleImportedReview(ctx, tx, workflow, attempt, converted); err != nil {
				return nil, err
			}
			continue
		}
		if attempt == nil || attempt.Report == nil {
			continue
		}
		receipt := *attempt.Report
		if converted.Decision != "" {
			if converted.Decision != string(report.TaskFail) || !attempt.Current || !workflow.Open || converted.Report == nil || converted.Report.ReturnTo == nil {
				continue
			}
			target := importedReturnTarget(attempt, converted, imported, *converted.Report.ReturnTo)
			if target == "" {
				continue
			}
			failedTasks, valid := workflowstore.TaskFailureTargets(workflow, attempt, []string{target})
			if !valid {
				continue
			}
			// The converted return decides this failure, not check states, so it names no tested checks.
			if err := workflow.RecordTaskDecision(ctx, tx, attempt, receipt, report.TaskFail, converted.CheckSerial, failedTasks, workflowstore.TestingResult{}); err != nil {
				return nil, err
			}
			returns = append(returns, importedReturn{attempt: failedTasks[0], finding: receipt.ID})
			failed = true
			continue
		}
		if !attempt.Current {
			// R34: the undecided report of a superseded or cancelled attempt is history only, with no
			// decision and no defect.
			if err := settleImportedReceipt(ctx, tx, receipt, report.Historical); err != nil {
				return nil, err
			}
			continue
		}
		launch, err := workflowstore.ReadRunLaunch(ctx, tx, issue, attempt.ID, int64(receipt.Launch))
		if err != nil {
			return nil, err
		}
		if launch.Placement == nil {
			return nil, workflowstore.ErrTaskStale
		}
		if !workflow.Open || launch.Retired {
			// History only: the receipt keeps the converted empty decision and records no defect.
			if err := settleImportedReceipt(ctx, tx, receipt, report.Historical); err != nil {
				return nil, err
			}
			continue
		}
		facts := receipt.Facts
		if facts.ReturnTo != nil {
			if target := importedReturnTarget(attempt, converted, imported, *facts.ReturnTo); target != "" {
				facts.FailedTasks = []string{target}
			}
			facts.ReturnTo = nil
		}
		if facts.Verdict == "fail" && workflow.ConvertedMerger(attempt) &&
			legionkit.ValidateMergerReturn(workflow, attempt, launch.Placement, facts) != nil {
			if err := workflow.RecordTaskDecision(ctx, tx, attempt, receipt, report.TaskFail, 0, []string{attempt.ID}, workflowstore.TestingResult{}); err != nil {
				return nil, err
			}
			failed = true
			continue
		}
		result, err := legionkit.TaskReportDecision(workflow, attempt, workflow.TaskForAttempt(attempt), launch.Placement, facts, false, false)
		if err != nil {
			return nil, err
		}
		if err := workflow.RecordTaskDecision(ctx, tx, attempt, receipt, result.Decision, result.Serial, result.Failed, result.Tested); err != nil {
			return nil, err
		}
		failed = failed || result.Decision == report.TaskFail
		waiting = waiting || result.Decision == report.TaskWaiting
	}
	if !failed && !waiting {
		return nil, nil
	}
	after, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	for _, returned := range returns {
		if err := resumeImportedTaskReturn(ctx, tx, after, returned.attempt, returned.finding); err != nil {
			return nil, err
		}
	}
	messages, err := legionkit.TaskDefectNotices(ctx, tx, issue, after, before)
	if err != nil {
		return nil, err
	}
	// An imported failure that traces to no attested input waits; the architect hears of it once.
	untraced, err := legionkit.TaskUntracedTestNotices(ctx, tx, issue, after)
	if err != nil {
		return nil, err
	}
	return legionkit.AppendTaskNotices(ctx, tx, broker, issue, legionkit.TaskWorkflowActor, append(messages, untraced...))
}

func resumeImportedTaskReturn(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt, finding string) error {
	source := workflow.Attempt(attempt)
	if source == nil || !source.Current {
		return nil
	}
	if source.TeamProject != workflow.Project || source.TeamIssue != "" {
		return workflowstore.ErrTaskStale
	}
	slot, task := workflow.MatchTask(source.TaskKey)
	if slot == nil || task == nil || slot.Attempt != source.ID {
		return nil
	}
	retry := workflow.LegacyTaskRetry(slot)
	if retry == nil || !slices.Contains(retry.Findings, finding) {
		return nil
	}
	dependencies, _ := workflow.DependencyInputs(*task)
	take := report.TaskTake{TeamRun: source.TeamRun, ReadinessRevision: slot.ReadinessRevision,
		DependencyInputs: dependencies, Retry: retry}
	_, err := workflow.RetryTask(ctx, tx, slot.Key, workflow.Project, take, func(*workflowstore.TaskAttempt, workflowstore.PlanTask) error {
		return nil
	})
	return err
}

func importedReturnTarget(attempt *workflowstore.TaskAttempt, converted workflowstore.TaskImportAttempt, imported []workflowstore.TaskImportAttempt, place int) string {
	named := ""
	for _, input := range attempt.Inputs {
		for _, target := range imported {
			if input.Attests && input.Attempt == target.ID && target.LegacyTask == converted.LegacyTask && target.LegacyPlace == place {
				named = target.Task
			}
		}
	}
	return named
}

// settleImportedReceipt sets the state of a receipt that the cutover import converted. The import
// proves the receipt's placed launch before it calls this. It does not use
// workflowstore.SetRunReportDisposition: that guard is for a live task launch's own report, which
// can only be applied, and never from a retired launch. The import makes the report of a closed
// workflow, a retired launch or a non-current attempt history only, and applies the legacy review
// of a current attempt, whose imported launch is retired by design.
func settleImportedReceipt(ctx context.Context, tx pgx.Tx, receipt report.Receipt, state string) error {
	_, err := tx.Exec(ctx, `update workflow_run_reports set state = $2, reason = '' where id = $1`, receipt.ID, state)
	return err
}

// importedReviewHistorical applies R34 to a converted legacy review: the review of a cancelled or
// superseded attempt stays history only. It is taskReportFor's historical test without the
// launch's retirement, because the import retires every legacy review's launch by design. A
// closed workflow, a stopped or cancelled task, an attempt that no longer holds its task, or a
// later launch of the same attempt makes the review history. The held-retro exception does not
// apply, because only a reviewer's attempt carries a legacy review.
func importedReviewHistorical(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, receipt report.Receipt) bool {
	slot := workflow.Slot(attempt.TaskKey)
	latest := attempt.LatestLaunch()
	current := attempt.Current && latest != nil && uint64(latest.Number) == receipt.Launch
	return !current || !workflow.Open || slot != nil && (slot.ClosedAt != nil || slot.Cancelled)
}

// settleImportedReview applies a converted legacy approval only while its attempt and launch are
// current. Otherwise the review stays history only, with no decision and no defect.
func settleImportedReview(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, converted workflowstore.TaskImportAttempt) error {
	if converted.LegacyReviewID <= 0 || converted.Decision != "" || attempt == nil || attempt.Definition.Role != "reviewer" ||
		converted.LegacyTask == "" || converted.LegacyPlace <= 0 || converted.Report == nil {
		return workflowstore.ErrTaskStale
	}
	receipt, err := workflowstore.ReadRunReport(ctx, tx, workflow.Issue, attempt.ID, converted.Report.ID)
	if err != nil {
		return err
	}
	if receipt.Status != report.Historical {
		return workflowstore.ErrTaskStale
	}
	if importedReviewHistorical(workflow, attempt, receipt) {
		return nil
	}
	ref := receipt.PullRequest
	if receipt.HandoffID == "" || receipt.HandoffVersion <= 0 ||
		receipt.Session == "" || receipt.Verdict != "pass" || !commitid.Valid(receipt.Commit) ||
		ref == nil || ref.Number <= 0 || workflow.Repository == nil || !strings.EqualFold(ref.Repository, *workflow.Repository) {
		return workflowstore.ErrTaskStale
	}
	launch, err := workflowstore.ReadRunLaunch(ctx, tx, workflow.Issue, attempt.ID, int64(receipt.Launch))
	if err != nil {
		return err
	}
	if launch.Placement == nil || launch.Placement.Revision != receipt.Commit || launch.Placement.PullRequest != ref.Number ||
		!strings.EqualFold(launch.Placement.Repository, ref.Repository) {
		return workflowstore.ErrTaskStale
	}
	pull := workflow.Pull(ref.Repository, ref.Number)
	if pull == nil || pull.Head == "" || pull.HeadRepository == "" {
		return core.Errorf(apicode.RunReportConflict, "Dispatch has not recorded the imported review's pull request head")
	}
	if pull.Head != receipt.Commit || !strings.EqualFold(pull.HeadRepository, ref.Repository) ||
		pull.State != "open" && pull.State != "merged" {
		return nil
	}
	approved := *attempt
	approved.Report = &receipt
	hasSource := false
	for _, edge := range attempt.Inputs {
		if source := workflow.Attempt(edge.Attempt); edge.Attests && source != nil && source.Report != nil &&
			source.Report.Commit == receipt.Commit && workflow.ReportedPull(source) == pull && workflow.IndependentOf(&approved, source) {
			hasSource = true
			break
		}
	}
	if !hasSource || !workflow.MatchesCurrentInputs(attempt) || !workflow.InputsCurrent(attempt) {
		return nil
	}
	result, err := legionkit.TaskReportDecision(workflow, attempt, workflow.TaskForAttempt(attempt), launch.Placement, receipt.Facts, false, false)
	if err != nil || result.Decision != "pass" {
		return err
	}
	if err := settleImportedReceipt(ctx, tx, receipt, report.Applied); err != nil {
		return err
	}
	receipt.Status = report.Applied
	return workflow.RecordTaskDecision(ctx, tx, attempt, receipt, result.Decision, result.Serial, result.Failed, result.Tested)
}
