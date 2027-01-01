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
	case errors.Is(err, workflowstore.ErrTaskReportHeld):
		return ErrReportHeld
	default:
		return err
	}
}

// ReleaseMergerCI settles the CI of the work that the attempt run of issue merges after a write
// ended the merger's hold of that work, when run is a merger: a required check that failed while
// the merger held that work starts its fix (workflowstore.ReleaseMergerCI). Only a generated merger
// or a merger that the import converted merges such work (workflowstore.MergedWork). It reads the
// workflow as callerProject's dependencies show it, and it returns the event, by actor, of the
// task whose fix started, with the notices that tell the running dependents of that work which fix
// is active.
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
	workflow, err := workflowstore.ReadTaskWorkflow(TaskDependencyContext(ctx, callerProject), tx, issue)
	if err != nil {
		return nil, err
	}
	basis := workflow.TaskNoticeBasis()
	task, err := workflow.ReleaseMergerCI(ctx, tx, run)
	if err != nil || task == "" {
		return nil, err
	}
	event, err := s.AppendEvent(ctx, tx, model.WorkflowTaskChanged.New(IssueOwner(issue).Event(actor), actor, report.TaskChanged{Task: task}))
	if err != nil {
		return nil, err
	}
	notices, err := AppendTaskDependentNotices(ctx, tx, s.Deps.Events, issue, basis)
	if err != nil {
		return nil, err
	}
	return append([]model.Event{event}, notices...), nil
}

func (s *Server) settleReopenedTaskCI(ctx context.Context, tx pgx.Tx, issue string, callerProject ProjectTie, actor model.Actor) ([]model.Event, error) {
	if tasks, err := workflowstore.HasTaskSlots(ctx, tx, issue); err != nil || !tasks {
		return nil, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(TaskDependencyContext(ctx, callerProject), tx, issue)
	if err != nil {
		return nil, err
	}
	basis := workflow.TaskNoticeBasis()
	fixed, err := workflow.SettleHeldCI(ctx, tx)
	if err != nil || len(fixed) == 0 {
		return nil, err
	}
	events := make([]model.Event, 0, len(fixed))
	for _, task := range fixed {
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

// taskReportDecision keeps the scheduler's rules (production checks on their recorded merge,
// review commits, the tester's own failure, held retros) and ReportCustody's rule that every
// current non-testing checker names the commit bound to its launch.
func TaskReportDecision(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts, historical, liveSubmission bool) (report.TaskDecision, int64, []string, error) {
	task := workflowstore.PlanTask(a.Definition)
	if facts.ReturnTo != nil || facts.Verdict != "" && facts.Verdict != "pass" && facts.Verdict != "fail" {
		return "", 0, nil, Errorf(apicode.RunReportInput, "a task report has a pass or fail verdict and no positional return")
	}
	if facts.Commit != "" && !commitid.Valid(facts.Commit) || task.ProducesWork() && facts.Commit == "" {
		return "", 0, nil, Errorf(apicode.RunReportInput, "the task requires an exact commit")
	}
	if source, production := workflow.ProductionSource(a); production {
		if source == nil {
			return "", 0, nil, ErrReportStale
		}
		_, merge, _ := workflow.ProductionMerge(a)
		if merge == "" || placement.Revision != merge {
			return "", 0, nil, ErrReportStale
		}
		if facts.Commit != merge {
			if liveSubmission && !historical {
				return "", 0, nil, Errorf(apicode.RunReportInput, "the production report must name its recorded merge commit %s", merge)
			}
			return "", 0, nil, ErrReportStale
		}
		if facts.Verdict == "" {
			return "", 0, nil, Errorf(apicode.RunReportInput, "the production check requires its verdict")
		}
		if facts.Verdict == "fail" {
			if len(facts.FailedTasks) != 0 && !slices.Equal(facts.FailedTasks, []string{source.Task}) {
				return "", 0, nil, Errorf(apicode.RunReportInput, "the production check must name the task it checked")
			}
			return report.TaskFail, 0, []string{source.ID}, nil
		}
		return report.TaskDecision(facts.Verdict), 0, nil, nil
	}
	reviewing := report.IsReviewTaskRole(task.Role, task.Type)
	if reviewing && placement.Revision != "" && facts.Commit == "" {
		return "", 0, nil, Errorf(apicode.RunReportInput, "a review task requires the commit it reviewed")
	}
	checking := reviewing || task.Checking()
	if checking && !task.ProducesWork() && placement.Revision != "" && facts.Commit != "" && facts.Commit != placement.Revision {
		if liveSubmission && !historical && !task.Testing() && a.Report == nil && workflow.InputsCurrent(a) {
			return "", 0, nil, Errorf(apicode.RunReportInput, "the check report must name the commit bound to this launch")
		}
		return "", 0, nil, ErrReportStale
	}
	if checking && !task.Testing() && facts.Verdict == "" {
		return "", 0, nil, Errorf(apicode.RunReportInput, "a review or acceptance task requires its verdict")
	}
	decision, serial := report.TaskPass, int64(0)
	if facts.Verdict == "fail" {
		decision = report.TaskFail
	}
	if task.Testing() && (historical || decision != report.TaskFail) {
		decision, serial = workflow.TestingDecision(a, placement, facts.Commit, historical)
	}
	if !historical && decision == report.TaskPass && !workflow.InputsCurrent(a) && !slices.ContainsFunc(workflow.FailureRounds, func(r workflowstore.TaskFailureRound) bool {
		return slices.Contains(r.Members, a.ID)
	}) {
		decision = report.TaskStale
	}
	if decision != report.TaskFail || workflow.HeldRetro(a) {
		return decision, serial, nil, nil
	}
	failed, valid := workflowstore.TaskFailureTargets(workflow, a, facts.FailedTasks)
	if !valid {
		return "", 0, nil, Errorf(apicode.RunReportInput, "the failing task must name the attested tasks it failed")
	}
	return decision, serial, failed, nil
}

// ValidateMergerReturn accepts a bound merger's return for a required check failure or an
// unresolved conflict at the assigned open pull's unchanged head and current base (R13, R23).
// The import of a legacy workflow asks it of a live converted merger's undecided failing report.
func ValidateMergerReturn(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, placement *report.Placement, facts report.Facts) error {
	source, pull, failed := workflow.MergerReturnChecks(attempt)
	if source == nil && workflow.ConvertedMerger(attempt) {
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
