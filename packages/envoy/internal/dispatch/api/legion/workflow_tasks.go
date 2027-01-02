package legion

import (
	"context"
	"crypto/sha256"
	"encoding/json"

	"errors"
	"fmt"

	"net/http"
	"reflect"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type IssueWorkflowRead struct {
	legionkit.IssueWorkflowSnapshot `dispatch:"private"`
	Plan                            *legionkit.PlanRecordRead `json:"plan"`
	Attempts                        []workflowAttemptRead     `json:"attempts" nullable:"false"`
	People                          workflowPeopleRead        `json:"people"`
	Asks                            []workflowIssueAskRead    `json:"asks" nullable:"false"`
}

type workflowAttemptRead struct {
	report.TaskAttempt
	Definition legionkit.AttemptPlanTaskRead `json:"definition"`
	Report     *core.RunReportRead           `json:"report,omitempty"`
}

func needsLegacyTaskTake(r *http.Request) bool {
	return r.Header.Get(report.TaskReturnModeHeader) != report.GroupedTaskReturnMode
}

func (s *Server) getIssueWorkflow(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	caller, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	tie, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := legionkit.Of(s.Server).ReadIssueWorkflowFor(legionkit.TaskDependencyContext(r.Context(), tie), key, &caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if core.ViewerHidesRows(r.Context()) {
		answer.TaskWorkflow.KeepStepsByWriter(core.RunSeen(r.Context()))
	}
	reader := core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: tie}
	project := tie.Key()
	seen := core.ReferenceSeen(r.Context())
	visibleTeam := func(teamProject string) bool {
		return teamProject == answer.TaskWorkflow.Project || reader.ProvesProjectDaemon(teamProject) || seen(teamProject)
	}
	if err := answer.TaskWorkflow.ProjectNativeSteps(r.Context(), s.Deps.Store.Pool, nil, visibleTeam); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer.TaskWorkflow.ProjectGoalTasks()
	if !reader.ProvesProjectDaemon(answer.TaskWorkflow.Project) {
		answer.People.Waits = slices.DeleteFunc(answer.People.Waits, func(wait workflowstore.WorkflowWait) bool {
			if wait.TaskWait == nil {
				return false
			}
			attempt := answer.TaskWorkflow.Attempt(wait.TaskWait.Attempt)
			return attempt == nil || attempt.TeamProject != "" && !visibleTeam(attempt.TeamProject)
		})
		answer.TaskWorkflow.FilterTaskTeamIdentity(visibleTeam)
	}
	answer.TaskWorkflow.ExposeOutsideLaunchBindings(reader.ProvesProjectDaemon)
	if reader.ProvesProjectDaemon(project) {
		answer.TaskWorkflow.ProjectFailureRoundFacts()
	}
	slots := answer.TaskWorkflow.VisibleTaskSlots(reader.ProvesProjectDaemon(project))
	if reader.ProvesProjectDaemon(project) && needsLegacyTaskTake(r) && !slices.Contains(model.IssueStatusesParked, answer.TaskWorkflow.Status) {
		for i := range slots {
			slot := &slots[i]
			held := answer.TaskWorkflow.Attempt(slot.Attempt)
			if held != nil && reader.ProvesProjectDaemon(held.TeamProject) && answer.TaskWorkflow.LegacyTaskRetry(slot) != nil {
				slot.Ready = true
			}
		}
	}
	answer.TaskWorkflow.Tasks = slots
	w.Header().Add("Vary", report.TaskReturnModeHeader)
	if texttrees.Wanted(r) {
		trees := texttrees.Built(true)
		read := IssueWorkflowRead{
			IssueWorkflowSnapshot: answer,
			Plan:                  legionkit.NewPlanRecordRead(answer.Plan, trees),
			Attempts:              make([]workflowAttemptRead, len(answer.Attempts)),
			People:                newWorkflowPeopleRead(answer.People, trees),
			Asks:                  make([]workflowIssueAskRead, len(answer.Asks)),
		}
		for index, attempt := range answer.Attempts {
			line := &read.Attempts[index]
			line.TaskAttempt = attempt
			line.Definition.AttemptPlanTask = attempt.Definition
			line.Definition.ReadTrees(trees)
			if attempt.Report != nil {
				line.Report = &core.RunReportRead{Receipt: *attempt.Report}
				documentkit.ShapeHandoffBody(trees, line.Report.Body, &line.Report.FieldTrees)
			}
		}
		for index, ask := range answer.Asks {
			if wait := ask.Wait; wait != nil {
				read.Asks[index].Wait = &workflowIssueWaitRead{
					WorkflowIssueWait: *wait,
					Answer:            texttrees.NewAskAnswer(wait.Answer, trees),
				}
			}
		}
		trees.Resolve()
		// workflowIssueAsks keeps the same ask rows in the same order and adds their waits.
		for index := range read.Asks {
			read.Asks[index].workflowAskRead = read.People.Asks[index]
		}
		core.WriteTreesJSON(w, r, read)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

// A take may acquire the executing issue's native plan in the same transaction.
type taskGrantWithNativePlan struct{ workflowstore.TaskGrant }

type taskAnswerWithEvents struct {
	answer any
	Events []model.Event
}

var errTaskTeamIssue = core.Errorf(apicode.RunReportForbidden, "the executing daemon must name its own team's issue")

type taskTeam struct {
	issue            string
	run              string
	architect        string
	admitsArchitect  bool
	absentWhenLocked bool
}

func (s *Server) mutateTask(w http.ResponseWriter, r *http.Request, personAllowed bool, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	s.mutateTaskGraph(w, r, personAllowed, nil, run)
}

func (s *Server) mutateTaskGraph(w http.ResponseWriter, r *http.Request, personAllowed bool, lock func(context.Context, pgx.Tx, core.IssueWriter, string) error, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	s.mutateTeamTask(w, r, &taskTeam{}, personAllowed, lock, run)
}

func (s *Server) mutateTeamTask(w http.ResponseWriter, r *http.Request, team *taskTeam, personAllowed bool, lock func(context.Context, pgx.Tx, core.IssueWriter, string) error, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.mutateTeamTask(w, r, team, personAllowed, lock, run)
	}) {
		return
	}
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) && !(personAllowed && writer.Credential.IsPerson()) {
		if !team.admitsArchitect {
			s.WriteHandlerError(w, r, legionkit.ErrReportDaemon)
			return
		}
		if team.architect = writer.ProvenSession(); team.architect == "" {
			s.WriteHandlerError(w, r, core.ErrTakeCaller)
			return
		}
	}
	ctx, key := r.Context(), r.PathValue("key")
	if access.HidesIssue(ctx, key) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if team.architect != "" {
		led, err := core.ReadTaskTeamOfArchitect(ctx, tx, team.architect, writer.CallerProject.Key())
		if err == nil && led.Issue == "" {
			err = core.ErrTakeCaller
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		team.issue = led.Issue
	}
	owners := legionkit.TaskTakeOwners(key, team.issue)
	if team.issue != "" && team.issue != key {
		if !writer.CallerProject.Is(core.LegionProjectOf(team.issue)) {
			s.WriteHandlerError(w, r, errTaskTeamIssue)
			return
		}
		project, _, err := core.IssueProject(ctx, tx, team.issue)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if team.absentWhenLocked = project == ""; team.absentWhenLocked {
			owners = legionkit.TaskTakeOwners(key, "")
		}
	}
	project, _, err := core.IssueProject(ctx, tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if project == "" {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	if lock != nil {
		if err := lock(ctx, tx, writer, project); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if team.architect != "" {
		led, err := core.ReadTaskTeamOfArchitect(ctx, tx, team.architect, writer.CallerProject.Key())
		if err == nil && led.Issue != team.issue {
			err = core.ErrTakeCaller
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		team.run = led.Run
	}
	err = core.TaskSourceScope(ctx, tx, writer, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	workflow, err := workflowstore.ReadTaskWorkflow(legionkit.TaskDependencyContext(ctx, writer.CallerProject), tx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	taskKey := r.PathValue("task")
	answer, changed, err := run(ctx, tx, writer, workflow, taskKey)
	if err != nil {
		s.WriteHandlerError(w, r, legionkit.TaskWriteError(err))
		return
	}
	var appending []model.Event
	if withEvents, ok := answer.(taskAnswerWithEvents); ok {
		answer, appending = withEvents.answer, withEvents.Events
	}
	changedTask := taskKey
	if changed {
		if slot, _ := workflow.MatchTask(taskKey); slot != nil {
			changedTask = slot.ID
		}
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(key).Event(writer.Actor), writer.Actor, report.TaskChanged{Task: changedTask}))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appending = append(appending, event)
		if returned, ok := answer.(taskReturnGrant); ok {
			if returned.requestID != "" {
				if _, err := tx.Exec(ctx, `insert into workflow_task_take_requests
					(issue_key, request_id, task_key, team_run, team_project, readiness_revision, attempt, return_digest, event_id, return_readiness_revision)
					values ($1, $2, $3, $4, $5, 0, $7, $8, $9, $6)`, key, returned.requestID, returned.Task,
					returned.TeamRun, writer.CallerProject.Key(), returned.revision, returned.Attempt, returned.digest, event.ID); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
			}
			noticeCtx := legionkit.TaskDependencyContext(ctx, writer.CallerProject)
			notices, err := legionkit.AppendTaskDependentNotices(noticeCtx, tx, s.Deps.Events, key, legionkit.TaskWorkflowActor.After(writer.Actor), returned.noticeBasis)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			appending = append(appending, notices...)
		}
	}
	toldTeam := ""
	if take, ok := answer.(taskGrantWithNativePlan); ok {
		toldTeam, answer = workflowstore.PlanningTaskKey, take.TaskGrant
	} else if changed && team.architect != "" {
		toldTeam = changedTask
	}
	if toldTeam != "" {
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(team.issue).Event(writer.Actor), writer.Actor,
			report.TaskChanged{Task: toldTeam}))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appending = append(appending, event)
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	switch result := answer.(type) {
	case taskReturnRefusal:
		code, ok := apicode.ByName(result.Code)
		if !ok {
			s.WriteHandlerError(w, r, fmt.Errorf("unknown task return refusal code %q", result.Code))
			return
		}
		s.WriteHandlerError(w, r, &apicode.Refused{Code: code, Message: result.Reason, Input: result.Input,
			StatusOverride: result.Status, RetryAfter: result.RetryAfter, Scope: result.Scope})
		return
	case taskReturnGrant:
		if !changed {
			events.ObserveCommittedID(ctx, result.eventID)
		}
		answer = result.TaskGrant
	}
	s.Publish(ctx, appending...)
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) takeTask(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[report.TaskTake](r)
	returning := core.V2Query[taskTakeQuery](r).Return
	requireArchitectSession := s.requiresOutsideTaskArchitectSession(r)
	team := taskTeam{issue: input.TeamIssue, admitsArchitect: true}
	s.mutateTeamTask(w, r, &team, false, nil, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		var err error
		if team.architect != "" {
			if input, err = architectTake(workflow, task, team, input); err != nil {
				return nil, false, err
			}
		}
		if input.TeamRun, err = core.RunReportUUID("team_run", input.TeamRun); err != nil {
			return nil, false, err
		}
		if input.RequestID, err = core.RunReportUUID("request_id", input.RequestID); err != nil {
			return nil, false, err
		}
		if input.ReadinessRevision < 1 {
			return nil, false, core.Errorf(apicode.RunReportInput, "readiness_revision must be positive")
		}
		if returning != (input.Retry != nil) {
			return nil, false, core.Errorf(apicode.RunReportInput, "return=true and retry must be sent together")
		}
		if input.Retry != nil {
			return retryHeldTask(ctx, tx, writer, workflow, task, input)
		}
		slot, definition := workflow.MatchTask(task)
		if slot == nil || definition == nil || slot.Key != definition.TaskKey() {
			return nil, false, workflowstore.ErrTaskMissing
		}
		if input.HeldAttempt != "" {
			grant, err := observeOutsideTaskGrant(ctx, tx, writer, workflow, slot, input, requireArchitectSession, team.absentWhenLocked)
			return grant, false, err
		}
		var authority workflowstore.TaskAuthority
		var tookNativePlan bool
		held := workflow.Attempt(slot.Attempt)
		if held != nil && workflow.RevokedByFold(held) {
			return nil, false, workflowstore.ErrTaskStale
		}
		if !workflow.Open && workflow.HeldRetro(held) && held.TeamIssue == workflow.Issue &&
			(input.TeamIssue == "" || input.TeamIssue == workflow.Issue) && input.Capability == nil &&
			writer.ProvesProjectDaemon(held.TeamProject) {
			authority, err = held.Authority, legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, held)
		} else {
			authority, err = authorizeTaskTake(ctx, tx, writer, workflow, *definition, input, &tookNativePlan, requireArchitectSession, team)
		}
		if err != nil {
			return nil, false, err
		}
		var legacyRetry *report.TaskRetry
		var noticeBasis workflowstore.TaskNoticeBasis
		legacy := held != nil && writer.ProvesProjectDaemon(held.TeamProject) && needsLegacyTaskTake(r)
		if legacy {
			legacyRetry = workflow.LegacyTaskRetry(slot)
			if legacyRetry != nil {
				noticeBasis = workflow.TaskNoticeBasis()
			}
		}
		grant, changed, err := workflow.Take(ctx, tx, task, writer.CallerProject.Key(), input, authority, legacy, legacyRetry, func() error {
			if legacyRetry != nil {
				return authorizeTaskReturn(ctx, tx, workflow, held, *definition, input.ArchitectSession, true)
			}
			if !workflow.Open && held != nil && held.TeamIssue != "" && held.TeamIssue != workflow.Issue {
				// A closed source can recover a saved outside grant on its executing issue.
				if latest := held.LatestLaunch(); latest != nil {
					target := core.RunReportTarget{Issue: workflow.Issue, Run: held.ID}
					if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, latest.Number, held.TeamIssue); err != nil {
						return err
					}
				}
			}
			if err := legionkit.RequireTaskSourceApproval(ctx, tx, workflow, *definition); err != nil {
				return err
			}
			return requireFleetSharesTaskNeeds(ctx, tx, workflow.Issue, *definition)
		})
		if err == nil && tookNativePlan {
			if !changed {
				return nil, false, workflowstore.ErrTaskStale
			}
			return taskGrantWithNativePlan{grant}, true, nil
		}
		if err == nil && changed && legacyRetry != nil {
			return taskReturnGrant{TaskGrant: grant, noticeBasis: noticeBasis}, true, nil
		}
		return grant, changed, err
	})
}

type taskReturnGrant struct {
	report.TaskGrant
	requestID   string
	digest      string
	revision    int64
	eventID     int64
	noticeBasis workflowstore.TaskNoticeBasis
}

type taskReturnRefusal struct {
	Code       string `json:"code"`
	Reason     string `json:"reason,omitempty"`
	Input      string `json:"input,omitempty"`
	Status     int    `json:"status,omitempty"`
	RetryAfter int    `json:"retry_after,omitempty"`
	Scope      string `json:"scope,omitempty"`
}

func authorizeTaskReturn(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt,
	definition workflowstore.PlanTask, architectSession string, nativeMayOmitArchitect bool,
) error {
	if slices.Contains(model.IssueStatusesParked, workflow.Status) {
		return core.Errorf(apicode.RunReportConflict, "the source issue is stopped")
	}
	if err := legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
		return err
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = workflow.Issue
	}
	if !nativeMayOmitArchitect || teamIssue != workflow.Issue || architectSession != "" {
		current, err := core.CurrentTaskArchitect(ctx, tx, teamIssue)
		if err != nil {
			return err
		}
		if current != architectSession || current == "" && teamIssue != workflow.Issue {
			return core.Errorf(apicode.RunReportForbidden, "the return needs the executing team's current architect")
		}
	}
	if err := legionkit.RequireTaskSourceApproval(ctx, tx, workflow, definition); err != nil {
		return err
	}
	return requireFleetSharesTaskNeeds(ctx, tx, workflow.Issue, definition)
}

func retryHeldTask(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow,
	task string, input report.TaskTake,
) (any, bool, error) {
	encoded, err := json.Marshal(struct {
		Task string
		Body report.TaskTake
	}{task, input})
	if err != nil {
		return nil, false, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(encoded))
	kept := taskReturnGrant{TaskGrant: report.TaskGrant{TeamRun: input.TeamRun}}
	var storedDigest, previous string
	var refusal *taskReturnRefusal
	var matchesTeam bool
	err = tx.QueryRow(ctx, `select coalesce(r.task_key, ''), coalesce(r.attempt::text, ''),
			coalesce(f.return_digest, r.return_digest, ''), coalesce(f.refusal, r.refusal),
			coalesce(r.event_id, 0), coalesce(a.previous_attempt::text, ''),
			coalesce(f.team_run, r.team_run) = $3::uuid and coalesce(f.team_project, r.team_project) = $4
		from (values ($1::text, $2::uuid)) wanted(issue_key, request_id)
		left join workflow_task_take_requests r using (issue_key, request_id)
		left join workflow_task_return_refusals f using (issue_key, request_id)
		left join workflow_task_attempts a on (a.issue_key, a.id) = (r.issue_key, r.attempt)
		where r.request_id is not null or f.request_id is not null`,
		workflow.Issue, input.RequestID, input.TeamRun, writer.CallerProject.Key()).
		Scan(&kept.Task, &kept.Attempt, &storedDigest, &refusal, &kept.eventID, &previous, &matchesTeam)
	switch {
	case err == nil:
		if !matchesTeam || storedDigest != digest || refusal == nil && previous != input.Retry.Attempt {
			return nil, false, core.Errorf(apicode.RunReportConflict, "the request identifier already names another take")
		}
		if refusal != nil {
			return *refusal, false, nil
		}
		return kept, false, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, false, err
	}
	if input.HeldAttempt != "" || input.Capability != nil || input.Retry.Attempt == "" || input.Retry.Receipt == "" {
		err = core.Errorf(apicode.RunReportInput, "retry requires a failed attempt and receipt and cannot observe or take another team's grant")
	} else {
		noticeBasis := workflow.TaskNoticeBasis()
		grant, retryErr := workflow.RetryTask(ctx, tx, task, writer.CallerProject.Key(), input, func(attempt *workflowstore.TaskAttempt, definition workflowstore.PlanTask) error {
			return authorizeTaskReturn(ctx, tx, workflow, attempt, definition, input.ArchitectSession, false)
		})
		if retryErr == nil {
			return taskReturnGrant{TaskGrant: grant, requestID: input.RequestID, digest: digest,
				revision: input.ReadinessRevision, noticeBasis: noticeBasis}, true, nil
		}
		err = retryErr
	}
	var refusalError *apicode.Refused
	if err = legionkit.TaskWriteError(err); !errors.As(err, &refusalError) {
		return nil, false, err
	}
	answer := taskReturnRefusal{Code: refusalError.Code.Name(), Reason: refusalError.Message, Input: refusalError.Input,
		Status: refusalError.StatusOverride, RetryAfter: refusalError.RetryAfter, Scope: refusalError.Scope}
	attempt := workflow.Attempt(input.Retry.Attempt)
	if attempt == nil {
		if slot, _ := workflow.MatchTask(task); slot != nil {
			attempt = workflow.Attempt(slot.Attempt)
		}
	}
	if attempt == nil {
		_, err = tx.Exec(ctx, `insert into workflow_task_return_refusals
			(issue_key, request_id, team_run, team_project, return_digest, refusal)
			values ($1, $2, $3, $4, $5, $6)`, workflow.Issue, input.RequestID, input.TeamRun, writer.CallerProject.Key(), digest, answer)
		return answer, false, err
	}
	_, err = tx.Exec(ctx, `insert into workflow_task_take_requests
		(issue_key, request_id, task_key, team_run, team_project, readiness_revision, attempt, return_digest, refusal)
		values ($1, $2, $3, $4, $5, 0, $6, $7, $8)`, workflow.Issue, input.RequestID, task, input.TeamRun, writer.CallerProject.Key(), attempt.ID, digest, answer)
	return answer, false, err
}

// architectTake is the take of the current architect of a team under its own credential. The request
// holds an ID alone: the rest is what stands under the lock. A team whose issue has no attempt of its
// own starts its run with this take. A task that the team holds already is answered with its grant.
func architectTake(workflow *workflowstore.TaskWorkflow, task string, team taskTeam, input report.TaskTake) (report.TaskTake, error) {
	if !reflect.DeepEqual(input, report.TaskTake{RequestID: input.RequestID}) {
		return input, core.Errorf(apicode.RunReportInput, "the take of an architect's own team holds request_id alone")
	}
	if team.issue == workflow.Issue {
		return input, core.Errorf(apicode.RunReportForbidden, "the daemon starts the tasks of your own issue %s; take a task of another issue", team.issue)
	}
	if team.run == "" {
		team.run = uuid.NewString()
	}
	slot, definition := workflow.MatchTask(task)
	if slot == nil || definition == nil || slot.Key != definition.TaskKey() {
		return input, workflowstore.ErrTaskMissing
	}
	if definition.ChildIssue != "" {
		return input, core.Errorf(apicode.RunReportConflict, "the task is bound to its child issue %s", definition.ChildIssue)
	}
	input.TeamIssue, input.TeamRun, input.ArchitectSession = team.issue, team.run, team.architect
	input.ReadinessRevision, input.DependencyInputs = slot.ReadinessRevision, slot.DependencyInputs
	held := workflow.Attempt(slot.Attempt)
	if held != nil && !slot.Ready && held.TeamIssue == team.issue && held.TeamRun == team.run {
		input.HeldAttempt = held.ID
		return input, nil
	}
	input.Capability = &report.TaskCapability{Repository: workflow.TaskSourceRepository(*definition), Role: definition.Role}
	return input, nil
}

func observeOutsideTaskGrant(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, slot *workflowstore.TaskSlot, input workflowstore.TaskTake, requireArchitectSession, teamAbsentWhenLocked bool) (workflowstore.TaskGrant, error) {
	if input.TeamIssue == "" || input.TeamIssue == workflow.Issue {
		return workflowstore.TaskGrant{}, core.Errorf(apicode.RunReportInput, "held_attempt requires an outside team")
	}
	id, err := core.RunReportUUID("held_attempt", input.HeldAttempt)
	if err != nil {
		return workflowstore.TaskGrant{}, err
	}
	plan, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject.Key(), requireArchitectSession, teamAbsentWhenLocked)
	if err != nil {
		return workflowstore.TaskGrant{}, err
	}
	attempt := workflow.Attempt(slot.Attempt)
	if plan == "" || !workflow.Open || slot.Ready || slot.ClosedAt != nil || slot.Cancelled || attempt == nil || !attempt.Current || attempt.ID != id ||
		!writer.CallerProject.Is(attempt.TeamProject) || attempt.TeamIssue != input.TeamIssue || attempt.TeamRun != input.TeamRun ||
		attempt.Authority.TeamPlanAttempt != plan {
		return workflowstore.TaskGrant{}, workflowstore.ErrTaskStale
	}
	if !workflow.OutsideGrantRecoverable(attempt) {
		return workflowstore.TaskGrant{}, workflowstore.ErrTaskStale
	}
	if err := legionkit.RequireTaskLaunchSourceApproval(ctx, tx, workflow, slot, attempt); err != nil {
		return workflowstore.TaskGrant{}, err
	}
	return workflowstore.TaskGrant{Task: slot.Key, Attempt: attempt.ID, TeamRun: attempt.TeamRun}, nil
}

func heldTaskRelease(writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task, team string) (*workflowstore.TaskSlot, error) {
	slot, plan := workflow.MatchTask(task)
	if slot == nil || plan == nil || slot.Key != plan.TaskKey() {
		return nil, workflowstore.ErrTaskMissing
	}
	if slot.Attempt == "" && slot.ClosedAt != nil {
		return nil, workflowstore.ErrTaskStale
	}
	owner := workflow.ReleaseOwner(slot)
	if owner == nil || owner.TeamRun != team || !writer.Credential.IsPerson() && !writer.ProvesProjectDaemon(owner.TeamProject) {
		return nil, workflowstore.ErrTaskStale
	}
	return slot, nil
}

func untakenTaskRelease(writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (*workflowstore.TaskSlot, error) {
	if !writer.Credential.IsPerson() && !writer.ProvesProjectDaemon(workflow.Project) {
		return nil, legionkit.ErrReportDaemon
	}
	slot := workflow.SelectedTaskSlot(task)
	if slot == nil {
		return nil, workflowstore.ErrTaskMissing
	}
	if slot.Attempt != "" {
		return nil, workflowstore.ErrTaskStale
	}
	return slot, nil
}

func (s *Server) closeTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, true, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := core.V2Body[report.TaskCloseInput](r)
		var release string
		if input.ReleaseID != "" {
			if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
				return nil, false, legionkit.ErrReportDaemon
			}
			var err error
			release, err = core.RunReportUUID("release_id", input.ReleaseID)
			if err != nil {
				return nil, false, err
			}
		}
		if input.TeamRun == "" && input.Attempt == "" {
			if release != "" {
				return nil, false, core.Errorf(apicode.RunReportInput, "release_id requires a held task attempt")
			}
			slot, err := untakenTaskRelease(writer, workflow, task)
			if err != nil {
				return nil, false, err
			}
			return workflow.CloseTask(ctx, tx, slot, "")
		}
		team, err := core.RunReportUUID("team_run", input.TeamRun)
		if err != nil {
			return nil, false, err
		}
		slot, err := heldTaskRelease(writer, workflow, task, team)
		if err != nil {
			return nil, false, err
		}
		attempt, err := core.RunReportUUID("attempt", input.Attempt)
		if err != nil {
			return nil, false, err
		}
		if slot.Attempt != attempt {
			return nil, false, workflowstore.ErrTaskStale
		}
		closed, changed, err := workflow.CloseTask(ctx, tx, slot, release)
		if err == nil && closed.ClosedAt != nil && writer.Credential.IsPerson() {
			closed.StopProofLaunches = workflow.TaskStopProofLaunches(closed)
		}
		return closed, changed, err
	})
}

func (s *Server) openTask(w http.ResponseWriter, r *http.Request) {
	s.mutateTask(w, r, true, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		input := core.V2Body[report.TaskOpenInput](r)
		if input.HandBack != nil {
			return handBackTask(ctx, tx, writer, workflow, task, input)
		}
		team := ""
		if input.TeamRun != "" {
			var err error
			team, err = core.RunReportUUID("team_run", input.TeamRun)
			if err != nil {
				return nil, false, err
			}
		}
		release, err := core.RunReportUUID("release_id", input.ReleaseID)
		if err != nil {
			return nil, false, err
		}
		var slot *workflowstore.TaskSlot
		if team == "" {
			if input.VerifiedTeamStop {
				return nil, false, core.Errorf(apicode.RunReportInput, "verified_team_stop requires a held task")
			}
			if slot, err = untakenTaskRelease(writer, workflow, task); err != nil {
				return nil, false, err
			}
		} else {
			if slot, err = heldTaskRelease(writer, workflow, task, team); err != nil {
				return nil, false, err
			}
			person := writer.Credential.IsPerson()
			if input.VerifiedTeamStop && !person ||
				slot.ClosedAt != nil && person && !input.VerifiedTeamStop {
				return nil, false, core.Errorf(apicode.RunReportConflict, "a person must verify the executing daemon and the task processes have stopped before attesting a release")
			}
		}
		opened, changed, err := workflow.OpenTask(ctx, tx, slot, release, input.Ended, input.VerifiedTeamStop)
		if err != nil || !changed {
			return opened, changed, err
		}
		var ends []report.LaunchEnd
		if input.VerifiedTeamStop {
			ends = input.Ended
		}
		events, err := legionkit.Of(s.Server).SettleHeldCI(ctx, tx, workflow.Issue, writer.CallerProject, writer.Actor, slot.ID, ends...)
		if err != nil {
			return nil, false, err
		}
		return taskAnswerWithEvents{answer: opened, Events: events}, true, nil
	})
}

var taskHandbackMismatchRefusal = apicode.Refusal{Condition: apicode.TaskHandbackCensusDiffers, Code: apicode.TaskHandbackMismatch}

// taskHandback is one hand-back act: the team run, the attempt it holds, the one launch it reserved
// with that launch's binding ID, and the release ID a retry names.
type taskHandback struct {
	team, release string
	launch        workflowstore.LaunchEnd
}

// parseTaskHandback reads the five fields of a hand-back act for workflowstore.HandBackTask. The
// open's hand_back member is read here, and so is any other request that asks for the act.
func parseTaskHandback(teamRun, attempt string, launch int64, bindingID, releaseID string) (taskHandback, error) {
	var act taskHandback
	var err error
	if act.team, err = core.RunReportUUID("team_run", teamRun); err != nil {
		return act, err
	}
	if act.launch.Attempt, err = core.RunReportUUID("attempt", attempt); err != nil {
		return act, err
	}
	if act.launch.BindingID, err = core.RunReportUUID("binding_id", bindingID); err != nil {
		return act, err
	}
	if act.release, err = core.RunReportUUID("release_id", releaseID); err != nil {
		return act, err
	}
	if launch < 1 {
		return act, core.Errorf(apicode.RunReportInput, "launch must be positive")
	}
	act.launch.Number = launch
	return act, nil
}

// handBackTask is the open's hand-back act: it gives a held task back open, in one write, after its
// team stopped before the one launch it reserved started. Only the executing team's proven daemon
// may; a signed-in person, who may open the task, is refused the act. A held state that differs
// refuses with TASK_HANDBACK_MISMATCH and writes nothing; the team then closes the task. A task its
// plan cancelled is no longer a task of the plan, so heldTaskRelease answers RUN_REPORT_NOT_FOUND.
// So while the team holds the task, the act never answers RUN_REPORT_CONFLICT, which a Dispatch
// that ignores hand_back answers to the plain open it reads.
func handBackTask(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string, input report.TaskOpenInput) (any, bool, error) {
	if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
		return nil, false, legionkit.ErrReportDaemon
	}
	if input.VerifiedTeamStop || len(input.Ended) != 0 {
		return nil, false, core.Errorf(apicode.RunReportInput, "hand_back takes an empty ended list and no verified_team_stop")
	}
	act, err := parseTaskHandback(input.TeamRun, input.HandBack.Attempt, input.HandBack.Launch, input.HandBack.BindingID, input.ReleaseID)
	if err != nil {
		return nil, false, err
	}
	slot, err := heldTaskRelease(writer, workflow, task, act.team)
	if err != nil {
		return nil, false, err
	}
	// HandBackTask refuses a cancelled slot as stale, but heldTaskRelease finds no plan task for one.
	return workflow.HandBackTask(ctx, tx, slot, act.release, act.launch)
}
