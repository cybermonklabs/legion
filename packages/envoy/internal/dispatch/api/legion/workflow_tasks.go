package legion

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"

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
	apiMoveCore.IssueWorkflowSnapshot `dispatch:"private"`
	People                            workflowPeopleRead     `json:"people"`
	Asks                              []workflowIssueAskRead `json:"asks" nullable:"false"`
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
	project, _, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := s.ReadIssueWorkflowFor(core.TaskDependencyContext(r.Context(), project), key, &caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: project}
	seen := core.ReferenceSeen(r.Context())
	visibleTeam := func(teamProject string) bool {
		return teamProject == answer.TaskWorkflow.Project || teamProject == project || seen(teamProject)
	}
	if err := answer.TaskWorkflow.ProjectNativeSteps(r.Context(), s.Deps.Store.Pool, nil, visibleTeam); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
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
	answer.TaskWorkflow.Tasks = answer.TaskWorkflow.VisibleTaskSlots()
	if texttrees.Wanted(r) {
		trees := texttrees.Built(true)
		read := IssueWorkflowRead{
			IssueWorkflowSnapshot: answer,
			People:                newWorkflowPeopleRead(answer.People, trees),
			Asks:                  make([]workflowIssueAskRead, len(answer.Asks)),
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
		core.WriteJSON(w, http.StatusOK, read)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

// A take may acquire the executing issue's native plan in the same transaction.
type taskGrantWithNativePlan struct{ workflowstore.TaskGrant }

var errTaskTeamIssue = core.Errorf(apicode.RunReportForbidden, "the executing daemon must name its own team's issue")

type taskTeam struct {
	issue            string
	absentWhenLocked bool
}

func (s *Server) mutateTask(w http.ResponseWriter, r *http.Request, personAllowed bool, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	s.mutateTaskGraph(w, r, personAllowed, nil, run)
}

func (s *Server) mutateTaskGraph(w http.ResponseWriter, r *http.Request, personAllowed bool, lock func(context.Context, pgx.Tx, core.IssueWriter, string) error, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	s.mutateTeamTask(w, r, &taskTeam{}, personAllowed, lock, run)
}

func (s *Server) mutateTeamTask(w http.ResponseWriter, r *http.Request, team *taskTeam, personAllowed bool, lock func(context.Context, pgx.Tx, core.IssueWriter, string) error, run func(context.Context, pgx.Tx, core.IssueWriter, *workflowstore.TaskWorkflow, string) (any, bool, error)) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if !writer.ProvesProjectDaemon(writer.CallerProject) && !(personAllowed && writer.Credential.IsPerson()) {
		s.WriteHandlerError(w, r, core.ErrReportDaemon)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	if access.HidesIssue(ctx, key) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	if lock != nil {
		core.MarkDependencyWrite(ctx)
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	owners := core.TaskTakeOwners(key, team.issue)
	if team.issue != "" && team.issue != key {
		if core.LegionProjectOf(team.issue) != writer.CallerProject {
			s.WriteHandlerError(w, r, errTaskTeamIssue)
			return
		}
		project, _, err := core.IssueProject(ctx, tx, team.issue)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if team.absentWhenLocked = project == ""; team.absentWhenLocked {
			owners = core.TaskTakeOwners(key, "")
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
	err = core.TaskSourceScope(ctx, tx, writer, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	workflow, err := workflowstore.ReadTaskWorkflow(core.TaskDependencyContext(ctx, writer.CallerProject), tx, key)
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
		s.WriteHandlerError(w, r, core.TaskWriteError(err))
		return
	}
	var appending []model.Event
	if changed {
		changedTask := taskKey
		if slot, _ := workflow.MatchTask(taskKey); slot != nil {
			changedTask = slot.ID
		}
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(key).Event(writer.Actor), writer.Actor, report.TaskChanged{Task: changedTask}))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if result, ok := answer.(taskReturnDecision); ok {
			result.EventID = event.ID
			if _, err := tx.Exec(ctx, `update workflow_task_return_answers
				set decision = $3 where issue_key = $1 and request_id = $2`,
				key, result.requestID, result); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		appending = append(appending, event)
	}
	if take, ok := answer.(taskGrantWithNativePlan); ok {
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(team.issue).Event(writer.Actor), writer.Actor,
			report.TaskChanged{Task: workflowstore.PlanningTaskKey}))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appending = append(appending, event)
		answer = take.TaskGrant
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if result, ok := answer.(taskReturnDecision); ok {
		if result.Code != "" {
			code, ok := apicode.ByName(result.Code)
			if !ok {
				s.WriteHandlerError(w, r, fmt.Errorf("unknown task return refusal code %q", result.Code))
				return
			}
			s.WriteHandlerError(w, r, &apicode.Refused{Code: code, Message: result.Reason, Input: result.Input,
				StatusOverride: result.Status, RetryAfter: result.RetryAfter, Scope: result.Scope})
			return
		}
		if !changed {
			events.ObserveCommittedID(ctx, result.EventID)
		}
		answer = result.Grant
	}
	s.Publish(ctx, appending...)
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) takeTask(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[report.TaskTake](r)
	requireArchitectSession := s.requiresOutsideTaskArchitectSession(r)
	team := taskTeam{issue: input.TeamIssue}
	s.mutateTeamTask(w, r, &team, false, nil, func(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, task string) (any, bool, error) {
		var err error
		if input.TeamRun, err = core.RunReportUUID("team_run", input.TeamRun); err != nil {
			return nil, false, err
		}
		if input.RequestID, err = core.RunReportUUID("request_id", input.RequestID); err != nil {
			return nil, false, err
		}
		if input.ReadinessRevision < 1 {
			return nil, false, core.Errorf(apicode.RunReportInput, "readiness_revision must be positive")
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
			authority, err = held.Authority, core.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, held)
		} else {
			authority, err = authorizeTaskTake(ctx, tx, writer, workflow, *definition, input, &tookNativePlan, requireArchitectSession, team.absentWhenLocked)
		}
		if err != nil {
			return nil, false, err
		}
		grant, changed, err := workflow.Take(ctx, tx, task, writer.CallerProject, input, authority, func() error {
			if !workflow.Open && held != nil && held.TeamIssue != "" && held.TeamIssue != workflow.Issue {
				// A closed source can recover a saved outside grant on its executing issue.
				if latest := held.LatestLaunch(); latest != nil {
					target := core.RunReportTarget{Issue: workflow.Issue, Run: held.ID}
					if err := core.RequireUnstoppedTaskLaunch(ctx, tx, target, latest.Number, held.TeamIssue); err != nil {
						return err
					}
				}
			}
			if err := core.RequireTaskSourceApproval(ctx, tx, workflow, *definition); err != nil {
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
		return grant, changed, err
	})
}

type taskReturnDecision struct {
	Digest     string           `json:"digest"`
	Grant      report.TaskGrant `json:"grant"`
	Code       string           `json:"code,omitempty"`
	Reason     string           `json:"reason,omitempty"`
	Input      string           `json:"input,omitempty"`
	Status     int              `json:"status,omitempty"`
	RetryAfter int              `json:"retry_after,omitempty"`
	Scope      string           `json:"scope,omitempty"`
	EventID    int64            `json:"event_id,omitempty"`
	requestID  string
}

func retryHeldTask(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow,
	task string, input report.TaskTake,
) (any, bool, error) {
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, false, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(encoded))
	var saved *taskReturnDecision
	var matches bool
	err = tx.QueryRow(ctx, `select decision, task_key = $3 and team_project = $4
		from workflow_task_return_answers where issue_key = $1 and request_id = $2
		union all
		select null::jsonb, false from workflow_task_take_requests where issue_key = $1 and request_id = $2`,
		workflow.Issue, input.RequestID, task, writer.CallerProject).Scan(&saved, &matches)
	if err == nil {
		if !matches || saved == nil || saved.Digest != digest {
			return nil, false, core.Errorf(apicode.RunReportConflict, "the request identifier already names another take")
		}
		return *saved, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	answer := taskReturnDecision{Digest: digest, requestID: input.RequestID}
	if input.HeldAttempt != "" || input.Capability != nil || input.Retry.Attempt == "" || input.Retry.Receipt == "" {
		err = core.Errorf(apicode.RunReportInput, "retry requires a failed attempt and receipt and cannot observe or take another team's grant")
	} else {
		answer.Grant, err = workflow.RetryTask(ctx, tx, task, writer.CallerProject, input, func(attempt *workflowstore.TaskAttempt, definition workflowstore.PlanTask) error {
			if slices.Contains(model.IssueStatusesParked, workflow.Status) {
				return core.Errorf(apicode.RunReportConflict, "the source issue is stopped")
			}
			if err := core.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
				return err
			}
			teamIssue := attempt.TeamIssue
			if teamIssue == "" {
				teamIssue = workflow.Issue
			}
			current, err := core.CurrentTaskArchitect(ctx, tx, teamIssue)
			if err != nil {
				return err
			}
			if current != input.ArchitectSession || current == "" && teamIssue != workflow.Issue {
				return core.Errorf(apicode.RunReportForbidden, "the return needs the executing team's current architect")
			}
			if err := core.RequireTaskSourceApproval(ctx, tx, workflow, definition); err != nil {
				return err
			}
			return requireFleetSharesTaskNeeds(ctx, tx, workflow.Issue, definition)
		})
	}
	if err != nil {
		var refusal *apicode.Refused
		if err = core.TaskWriteError(err); !errors.As(err, &refusal) {
			return nil, false, err
		}
		answer.Code, answer.Reason, answer.Input = refusal.Code.Name(), refusal.Message, refusal.Input
		answer.Status, answer.RetryAfter, answer.Scope = refusal.StatusOverride, refusal.RetryAfter, refusal.Scope
	}
	_, err = tx.Exec(ctx, `insert into workflow_task_return_answers
		(issue_key, request_id, task_key, team_project, decision) values ($1, $2, $3, $4, $5)`,
		workflow.Issue, input.RequestID, task, writer.CallerProject, answer)
	return answer, answer.Code == "", err
}

func observeOutsideTaskGrant(ctx context.Context, tx pgx.Tx, writer core.IssueWriter, workflow *workflowstore.TaskWorkflow, slot *workflowstore.TaskSlot, input workflowstore.TaskTake, requireArchitectSession, teamAbsentWhenLocked bool) (workflowstore.TaskGrant, error) {
	if input.TeamIssue == "" || input.TeamIssue == workflow.Issue {
		return workflowstore.TaskGrant{}, core.Errorf(apicode.RunReportInput, "held_attempt requires an outside team")
	}
	id, err := core.RunReportUUID("held_attempt", input.HeldAttempt)
	if err != nil {
		return workflowstore.TaskGrant{}, err
	}
	plan, err := authorizedOutsideTeamPlan(ctx, tx, input, writer.CallerProject, requireArchitectSession, teamAbsentWhenLocked)
	if err != nil {
		return workflowstore.TaskGrant{}, err
	}
	attempt := workflow.Attempt(slot.Attempt)
	if plan == "" || !workflow.Open || slot.Ready || slot.ClosedAt != nil || slot.Cancelled || attempt == nil || !attempt.Current || attempt.ID != id ||
		attempt.TeamProject != writer.CallerProject || attempt.TeamIssue != input.TeamIssue || attempt.TeamRun != input.TeamRun ||
		attempt.Authority.TeamPlanAttempt != plan {
		return workflowstore.TaskGrant{}, workflowstore.ErrTaskStale
	}
	if !workflow.OutsideGrantRecoverable(attempt) {
		return workflowstore.TaskGrant{}, workflowstore.ErrTaskStale
	}
	if err := core.RequireTaskLaunchSourceApproval(ctx, tx, workflow, slot, attempt); err != nil {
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
		return nil, core.ErrReportDaemon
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
			if !writer.ProvesProjectDaemon(writer.CallerProject) {
				return nil, false, core.ErrReportDaemon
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
		if team == "" {
			if input.VerifiedTeamStop {
				return nil, false, core.Errorf(apicode.RunReportInput, "verified_team_stop requires a held task")
			}
			slot, err := untakenTaskRelease(writer, workflow, task)
			if err != nil {
				return nil, false, err
			}
			return workflow.OpenTask(ctx, tx, slot, release, input.Ended, false)
		}
		slot, err := heldTaskRelease(writer, workflow, task, team)
		if err != nil {
			return nil, false, err
		}
		person := writer.Credential.IsPerson()
		if input.VerifiedTeamStop && !person ||
			slot.ClosedAt != nil && person && !input.VerifiedTeamStop {
			return nil, false, core.Errorf(apicode.RunReportConflict, "a person must verify the executing daemon and the task processes have stopped before attesting a release")
		}
		return workflow.OpenTask(ctx, tx, slot, release, input.Ended, input.VerifiedTeamStop)
	})
}
