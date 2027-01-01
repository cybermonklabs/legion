package core

import (
	"context"
	"crypto/subtle"
	"errors"

	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type IssueWorkflowSnapshot struct {
	*workflowstore.TaskWorkflow
	report.WorkflowIssueFacts
	Plan               *model.PlanRecord                `json:"plan"`
	People             workflowstore.WorkflowPeople     `json:"people"`
	Asks               []workflowIssueAsk               `json:"asks" nullable:"false"`
	Approval           workflowApprovalBasis            `json:"approval" required:"true"`
	OpeningPullRequest *report.ResultPullRequest        `json:"opening_pull_request" nullable:"true"`
	LegacyMergedPulls  []workflowstore.LegacyMergedPull `json:"legacy_merged_pulls,omitempty"`
}

func (s *Server) ReadIssueWorkflowFor(ctx context.Context, key string, caller *model.Actor) (answer IssueWorkflowSnapshot, err error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return answer, err
	}
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := applyTaskApprovalReadiness(ctx, tx, workflow); err != nil {
			return err
		}
		if err := workflow.FilterTaskDependencyEvidence(ctx, tx); err != nil {
			return err
		}
		answer.TaskWorkflow = workflow
		answer.OpeningPullRequest = workflow.OpeningGitHubReference.PullRequest()
		if workflow.Plan != nil {
			plan := PlanRecord(*workflow.Plan)
			answer.Plan = &plan
		}
		answer.WorkflowIssueFacts, err = readWorkflowIssueFacts(ctx, tx, workflow)
		if err != nil {
			return err
		}
		if caller != nil {
			if caller.Kind == "session" && caller.Proven {
				answer.LegacyMergedPulls, err = workflow.ReadLegacyMergedPulls(ctx, tx, caller.ID)
				if err != nil {
					return err
				}
			}
			if err := workflow.ProjectReviewChecks(ctx, tx, ReadReviewCIEvidence); err != nil {
				return err
			}
			answer.Approval, err = readWorkflowApproval(ctx, tx, key)
			if err != nil {
				return err
			}
			answer.People, err = readWorkflowPeopleFor(ctx, tx, key, *caller)
			if err != nil {
				return err
			}
			answer.Asks = workflowIssueAsks(answer.People)
			waits, err := workflow.TaskWaits(ctx, tx)
			if err != nil {
				return err
			}
			for _, wait := range waits {
				answer.People.Waits = append(answer.People.Waits, workflowstore.WorkflowWait{
					ID: wait.ID, TaskKey: &wait.Task, Attempt: &wait.Attempt,
					Current: wait.Current, TaskWait: &wait,
				})
			}
		}
		return nil
	})
	return answer, err
}

func TaskWriteError(err error) error {
	switch {
	case errors.Is(err, workflowstore.ErrTaskMissing):
		return Errorf(apicode.RunReportMissing, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskIssueClosed):
		return Errorf(apicode.IssueClosed, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskStale):
		return Errorf(apicode.RunReportConflict, "%s", err)
	case errors.Is(err, workflowstore.ErrTaskReportInput):
		return Errorf(apicode.RunReportInput, "%s", err)
	default:
		return err
	}
}

// ReleaseMergerCI settles the held CI of issue after a write retired the launch of the attempt run
// or recorded its end, when run is a merger (SettleHeldCI). Only a generated merger or a merger
// that the import converted holds work (workflowstore.MergedWork).
func (s *Server) ReleaseMergerCI(ctx context.Context, tx pgx.Tx, issue, run string, callerProject ProjectTie, actor model.Actor) ([]model.Event, error) {
	var key, role string
	err := tx.QueryRow(ctx, `select task_key, coalesce(task->>'role', '') from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, issue, run).Scan(&key, &role)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !workflowstore.GeneratedMerger(key) && role != "merger" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.SettleHeldCI(ctx, tx, issue, callerProject, actor)
}

// SettleHeldCI settles the CI of the work that a write on issue can have released: a required
// check that failed while a merger held the work, or at the head of a released task's kept result,
// starts its fix (workflowstore.TaskWorkflow.SettleHeldCI). It reads the workflow as
// callerProject's dependencies show it, and it returns the event, by actor, of each task whose fix
// started, with the notices that tell the running dependents of that work which fix is active.
func (s *Server) SettleHeldCI(ctx context.Context, tx pgx.Tx, issue string, callerProject ProjectTie, actor model.Actor) ([]model.Event, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(TaskDependencyContext(ctx, callerProject), tx, issue)
	if err != nil {
		return nil, err
	}
	basis := workflow.TaskNoticeBasis()
	tasks, err := workflow.SettleHeldCI(ctx, tx)
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	events := make([]model.Event, 0, len(tasks))
	for _, task := range tasks {
		event, err := s.AppendEvent(ctx, tx, model.WorkflowTaskChanged.New(IssueOwner(issue).Event(actor), actor, report.TaskChanged{Task: task}))
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	notices, err := AppendTaskDependentNotices(ctx, tx, s.Deps.Events, issue, basis)
	if err != nil {
		return nil, err
	}
	return append(events, notices...), nil
}

func (s *Server) settleReopenedTaskCI(ctx context.Context, tx pgx.Tx, issue string, callerProject ProjectTie, actor model.Actor) ([]model.Event, error) {
	if tasks, err := workflowstore.HasTaskSlots(ctx, tx, issue); err != nil || !tasks {
		return nil, err
	}
	return s.SettleHeldCI(ctx, tx, issue, callerProject, actor)
}

func RequireUnstoppedTaskLaunch(ctx context.Context, tx pgx.Tx, target RunReportTarget, number int64, teamIssue string) error {
	var eligible bool
	err := tx.QueryRow(ctx, `
		with lifecycle as (
			select id, seq, stops_work from workflow_task_issue_lifecycle where issue_key = $4
			union all
			select id, seq, true from events where issue_key = $4 and
				(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled'
					and seq > coalesce((select (task->>'team_seq')::bigint from workflow_task_attempts where issue_key = $1 and id = $2), 0))
		)
		select (team.closed_at is not null or coalesce((select not stops_work from lifecycle order by seq desc limit 1), true))
			and (l.launch is null or (l.team_lifecycle_event_id is not null
				and not exists (select 1 from lifecycle where stops_work and id > l.team_lifecycle_event_id)))
		from issues team left join workflow_run_launches l on l.issue_key = $1 and l.run_id = $2 and l.launch = $3
		where team.key = $4`,
		target.Issue, target.Run, number, teamIssue).Scan(&eligible)
	if err != nil {
		return err
	}
	if !eligible {
		return ErrReportStale
	}
	return nil
}

func AuthorizeTaskLaunchSession(ctx context.Context, tx pgx.Tx, target RunReportTarget, number int64, writer IssueWriter,
	attempt *workflowstore.TaskAttempt, latest *workflowstore.AttemptLaunch, launchReady bool, headers http.Header) error {
	session := headers.Get("X-Dispatch-Task-Session")
	team := headers.Get("X-Dispatch-Task-Team")
	binding := headers.Get("X-Dispatch-Task-Binding")
	if attempt.TeamIssue != "" && !writer.CallerProject.Is(attempt.TeamProject) {
		return ErrReportSession
	}
	if session == "" && team == "" && binding == "" {
		// The bound worker can still receive a notice that its inputs changed.
		if latest.Session == "" || latest.Session != writer.Caller.ID {
			return ErrReportSession
		}
		return nil
	}
	if !writer.ProvesProjectDaemon(attempt.TeamProject) || team == "" || attempt.TeamRun != team ||
		session == "" || latest.Session != session || binding == "" {
		return ErrReportSession
	}
	if !launchReady {
		return ErrReportStale
	}
	launch, err := workflowstore.ReadTaskLaunch(ctx, tx, target.Issue, attempt.ID, number)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(launch.BindingID), []byte(binding)) != 1 {
		return ErrReportSession
	}
	return nil
}

func RequireCurrentTaskLaunchTeam(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt) error {
	if !workflow.Open && workflow.HeldRetro(attempt) && attempt.TeamIssue == workflow.Issue {
		held := workflow.Attempt(workflow.PlanCustody.Attempt)
		if held == nil || !held.Current || held.ID != attempt.Authority.TeamPlanAttempt ||
			held.TeamProject != attempt.TeamProject || held.TeamRun != attempt.TeamRun {
			return ErrReportStale
		}
		return nil
	}
	return taskAttemptTeamCurrent(ctx, tx, workflow.Issue, attempt)
}

func RequireTaskLaunchSourceApproval(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow,
	slot *workflowstore.TaskSlot, attempt *workflowstore.TaskAttempt,
) error {
	approval := workflowstore.PlanTask(attempt.Definition)
	if !approval.RequiresSourceApproval() {
		return nil
	}
	task := workflow.PlanTask(slot.ID)
	if slot.Attempt != attempt.ID || task == nil || task.TaskKey() != attempt.TaskKey {
		return ErrReportStale
	}
	approval.ID = task.ID
	return RequireTaskSourceApproval(ctx, tx, workflow, approval)
}

// taskDecision is what a task report decides, and for a testing task what its checks read and what
// the answer to the report tells the tester.
type TaskDecision struct {
	Decision report.TaskDecision         `json:"-" dispatch:"private"`
	Serial   int64                       `json:"-" dispatch:"private"`
	Failed   []string                    `json:"-" dispatch:"private"`
	Tested   workflowstore.TestingResult `json:"-" dispatch:"private"`
	Notice   string                      `json:"-" dispatch:"private"`
}

const testerVerdictNotice = "Dispatch did not use your verdict; the recorded checks decide."

// taskReportDecision keeps the scheduler's rules (production checks on their recorded merge,
// review commits, held retros) and ReportCustody's rule that every current non-testing checker
// names the commit bound to its launch. The recorded checks decide a testing task, whatever verdict
// its report states. A live report that names no commit is judged at its pull request's head now.
func TaskReportDecision(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts, historical, liveSubmission bool) (TaskDecision, error) {
	task := workflowstore.PlanTask(a.Definition)
	if facts.ReturnTo != nil || facts.Verdict != "" && facts.Verdict != "pass" && facts.Verdict != "fail" {
		return TaskDecision{}, Errorf(apicode.RunReportInput, "a task report has a pass or fail verdict and no positional return")
	}
	if facts.Commit != "" && !commitid.Valid(facts.Commit) || task.ProducesWork() && facts.Commit == "" {
		return TaskDecision{}, Errorf(apicode.RunReportInput, "the task requires an exact commit")
	}
	if source, production := workflow.ProductionSource(a); production {
		if source == nil {
			return TaskDecision{}, ErrReportStale
		}
		_, merge, _ := workflow.ProductionMerge(a)
		if merge == "" || placement.Revision != merge {
			return TaskDecision{}, ErrReportStale
		}
		if facts.Commit != merge {
			if liveSubmission && !historical {
				return TaskDecision{}, Errorf(apicode.RunReportInput, "the production report must name its recorded merge commit %s", merge)
			}
			return TaskDecision{}, ErrReportStale
		}
		if facts.Verdict == "" {
			return TaskDecision{}, Errorf(apicode.RunReportInput, "the production check requires its verdict")
		}
		if facts.Verdict == "fail" {
			if len(facts.FailedTasks) != 0 && !slices.Equal(facts.FailedTasks, []string{source.Task}) {
				return TaskDecision{}, Errorf(apicode.RunReportInput, "the production check must name the task it checked")
			}
			return TaskDecision{Decision: report.TaskFail, Failed: []string{source.ID}}, nil
		}
		return TaskDecision{Decision: report.TaskDecision(facts.Verdict)}, nil
	}
	reviewing := report.IsReviewTaskRole(task.Role, task.Type)
	if reviewing && placement.Revision != "" && facts.Commit == "" {
		return TaskDecision{}, Errorf(apicode.RunReportInput, "a review task requires the commit it reviewed")
	}
	checking := reviewing || task.Checking()
	if checking && !task.ProducesWork() && placement.Revision != "" && facts.Commit != "" && facts.Commit != placement.Revision {
		if liveSubmission && !historical && !task.Testing() && a.Report == nil && workflow.InputsCurrent(a) {
			return TaskDecision{}, Errorf(apicode.RunReportInput, "the check report must name the commit bound to this launch")
		}
		return TaskDecision{}, ErrReportStale
	}
	if checking && !task.Testing() && facts.Verdict == "" {
		return TaskDecision{}, Errorf(apicode.RunReportInput, "a review or acceptance task requires its verdict")
	}
	result := TaskDecision{Decision: report.TaskPass}
	if task.Testing() {
		// The checks can fail the report later, so its failed_tasks must name attested inputs now.
		if _, valid := workflowstore.TaskFailureTargets(workflow, a, facts.FailedTasks); len(facts.FailedTasks) != 0 && !valid {
			return TaskDecision{}, Errorf(apicode.RunReportInput, "the failing task must name the attested tasks it failed: failed_tasks names a task that this test does not attest")
		}
		head := workflowstore.TestedHead(placement, facts.Commit)
		if liveSubmission && !historical {
			head = workflow.CompletionHead(placement, facts.Commit)
		}
		result.Decision, result.Serial, result.Tested = workflow.TestingDecision(a, placement, head)
		if facts.Verdict != "" {
			result.Notice = testerVerdictNotice
		}
		// A failure that the checks do not trace to an attested input returns no task. So a live
		// report must name the tasks it failed when such a failure shows now, or when it states a
		// failure while the checks wait. Any other report that waits is accepted.
		if _, single := workflowstore.TaskFailureTargets(workflow, a, nil); liveSubmission && !historical && !single &&
			len(facts.FailedTasks) == 0 && !result.Tested.Traced &&
			(result.Decision == report.TaskFail || result.Decision == report.TaskWaiting && facts.Verdict == "fail") {
			return TaskDecision{}, Errorf(apicode.RunReportInput, "the failing task must name the attested tasks it failed: this test attests several tasks, and its checks do not show which of them a failure belongs to; name each failed task in failed_tasks, or report again once the checks pass")
		}
	} else if facts.Verdict == "fail" {
		result.Decision = report.TaskFail
	}
	if !historical && result.Decision == report.TaskPass && !workflow.InputsCurrent(a) && !slices.ContainsFunc(workflow.FailureRounds, func(r workflowstore.TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID)
	}) {
		result.Decision = report.TaskStale
	}
	if result.Decision != report.TaskFail || workflow.HeldRetro(a) {
		return result, nil
	}
	failed, valid := workflowstore.TaskFailureTargets(workflow, a, facts.FailedTasks)
	if task.Testing() {
		failed, valid = workflowstore.TestingFailureTargets(workflow, a, facts.FailedTasks, result.Tested)
		if !valid && len(facts.FailedTasks) == 0 {
			// Only a historical or imported report gets here. Its failure traces to no attested
			// input and it names none, so it returns no task and the test stays in testing.
			result.Decision = report.TaskWaiting
			return result, nil
		}
	}
	if !valid {
		return TaskDecision{}, Errorf(apicode.RunReportInput, "the failing task must name the attested tasks it failed")
	}
	result.Failed = failed
	return result, nil
}

// ValidateMergerReturn accepts a bound merger's return for a required check failure or an
// unresolved conflict at the assigned open pull's unchanged head and current base (R13, R23). A
// return names the head and no pull request, as every failing report of a merger does. Dispatch
// asks it of each failing report of a live generated or converted merger, and the import of a
// legacy workflow asks it of a live converted merger's undecided failing report.
func ValidateMergerReturn(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts) error {
	if facts.PullRequest != nil || facts.ReturnTo != nil {
		return Errorf(apicode.RunReportInput, "a merger report requires the head and merge commit of its assigned pull request, "+
			"or returns the work it merges with a failed verdict, its head and no pull_request")
	}
	source, pull, failed := workflow.MergerReturnChecks(attempt)
	if source == nil && workflowstore.ConvertedMerger(attempt) {
		return Errorf(apicode.RunReportConflict, "no single producer's result binds this merger's pull request, so it has no work to return")
	}
	if source == nil || source.Report == nil || !source.Current || source.Delivered || source.Decision != report.TaskPass {
		return Errorf(apicode.RunReportConflict, "the work this merger merges is no longer current and passing, so it has no unmerged work to return")
	}
	if pull == nil || pull.State != "open" || !strings.EqualFold(pull.Repository, placement.Repository) || pull.Number != placement.PullRequest {
		return Errorf(apicode.RunReportConflict, "a merger returns only the unmerged work of its assigned open pull request")
	}
	if facts.Commit != pull.Head {
		return Errorf(apicode.RunReportInput, "a merger's return names the assigned pull request's head %s", pull.Head)
	}
	if len(facts.FailedTasks) > 1 || len(facts.FailedTasks) == 1 && facts.FailedTasks[0] != source.Task && facts.FailedTasks[0] != source.TaskKey {
		return Errorf(apicode.RunReportInput, "a merger's return names no task other than the one it merges, %s", source.TaskKey)
	}
	if source.Report.Commit != pull.Head {
		return Errorf(apicode.RunReportConflict, "the assigned head %s is not the merged work's head %s, so the merger repairs what its base merge changed", pull.Head, source.Report.Commit)
	}
	if len(failed) == 0 && !workflow.MergerHasCurrentConflict(source, pull, placement) {
		return Errorf(apicode.RunReportConflict, "Dispatch has recorded no required check that failed at %s; "+
			"a merger reports an incidental defect without returning work", pull.Head)
	}
	return nil
}
