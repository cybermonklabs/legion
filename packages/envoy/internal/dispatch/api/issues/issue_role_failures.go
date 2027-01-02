package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// roleFailureCausePattern is the form of the word that says why an agent failed: a lowercase
// letter, then lowercase letters, digits and underscores, at most 64 bytes, as the daemon's own
// failure causes (launch_refused, never_registered, died, provider_error) are.
const roleFailureCausePattern = `^[a-z][a-z0-9_]{0,63}$`

// roleFailureDetailMax is the most Unicode code points the text of an agent failure holds.
const roleFailureDetailMax = 2000

var (
	roleFailureCause     = regexp.MustCompile(roleFailureCausePattern)
	roleFailureShortTask = regexp.MustCompile(contracts.StepTaskPattern)
)

// roleFailureInput is the body of POST /api/v2/issues/{key}/role-failures: one failure of an agent of
// one of the issue's roles, as the issue's Legion daemon saw it.
type roleFailureInput struct {
	Kind        string       `json:"kind" required:"true" enum:"start_failed,process_lost"`
	Role        string       `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Task        string       `json:"task"`
	TaskBinding string       `json:"task_binding,omitempty" format:"uuid"`
	Session     string       `json:"session" maxLength:"256"`
	Cause       string       `json:"cause" required:"true" pattern:"^[a-z][a-z0-9_]{0,63}$"`
	Detail      string       `json:"detail" maxLength:"2000"`
	Launch      int64        `json:"launch" required:"true" minimum:"1"`
	At          time.Time    `json:"at" required:"true"`
	Actor       *model.Actor `json:"actor"`
}

// roleFailureRecorded is the answer of POST /api/v2/issues/{key}/role-failures: the issue event that
// holds the failure, by its id and its place in the issue's log.
type roleFailureRecorded struct {
	Issue     string                            `json:"issue"`
	EventID   int64                             `json:"event_id" minimum:"1"`
	Seq       int                               `json:"seq" minimum:"1"`
	CreatedAt time.Time                         `json:"created_at"`
	Failure   model.IssueRoleFailedEventPayload `json:"failure"`
}

// roleFailureRefusal names what is wrong with a failure the daemon sent, or "" for one Dispatch
// takes.
func roleFailureRefusal(key string, input roleFailureInput) string {
	switch {
	case !slices.Contains(model.RoleFailureKinds, input.Kind):
		return fmt.Sprintf("kind %q is no kind of an agent failure: send %s", input.Kind, strings.Join(model.RoleFailureKinds, " or "))
	case !legionclaim.IsRole(input.Role):
		return fmt.Sprintf("role %q is no role of an issue: a role is a name of %s other than controller", input.Role, legionclaim.RolePattern)
	case strings.ContainsRune(input.Task, 0):
		return "task contains a NUL character"
	case input.TaskBinding != "" && input.Task == "":
		return "task_binding requires the workflow slot key in task"
	case input.Session != "" && (!text.IsSessionID(input.Session) || len(input.Session) > maxRoleHolderSessionBytes):
		return fmt.Sprintf("session %q is no session id: a session id is at most %d bytes, and it holds no whitespace, no control character and none of / ? # < > \" ' ` [ ] |",
			input.Session, maxRoleHolderSessionBytes)
	case !roleFailureCause.MatchString(input.Cause):
		return fmt.Sprintf("cause %q is no cause: a cause is one word of %s, such as launch_refused or died", input.Cause, roleFailureCausePattern)
	case utf8.RuneCountInString(input.Detail) > roleFailureDetailMax:
		return fmt.Sprintf("detail holds %d characters, over the %d an agent failure keeps", utf8.RuneCountInString(input.Detail), roleFailureDetailMax)
	case input.Launch < 1:
		return fmt.Sprintf("launch %d is no launch: a launch is the daemon's number of it, a whole number from 1", input.Launch)
	case input.At.IsZero():
		return fmt.Sprintf("at is required: the time the daemon saw the failure on %s, as an RFC 3339 time", key)
	}
	return ""
}

type roleFailureTask struct {
	value, binding string
	outside        bool
}

type roleFailureLaunch struct {
	Binding string
	Outside bool
}

const roleFailureLaunches = `
	from workflow_run_launches l
	join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id
	where l.kind = 'task' and a.task_key = $2 and a.team_project = $3
		and coalesce(nullif(a.task->>'team_issue', ''), a.issue_key) = $1`

func (launch roleFailureLaunch) record(task string) roleFailureTask {
	if launch.Outside {
		task = ""
	}
	return roleFailureTask{value: task, binding: launch.Binding, outside: launch.Outside}
}

func roleFailureTaskRecord(ctx context.Context, tx pgx.Tx, issue, project string, input roleFailureInput) (roleFailureTask, error) {
	var launch roleFailureLaunch
	if input.TaskBinding != "" {
		binding, err := uuid.Parse(input.TaskBinding)
		if err != nil || binding == uuid.Nil {
			return roleFailureTask{}, core.Errorf(apicode.InvalidBody, "task_binding must be a nonzero UUID")
		}
		err = tx.QueryRow(ctx, `select l.binding_id::text, a.issue_key <> $1`+roleFailureLaunches+` and l.binding_id = $4`,
			issue, input.Task, project, binding).Scan(&launch.Binding, &launch.Outside)
		if errors.Is(err, pgx.ErrNoRows) {
			return roleFailureTask{}, core.Errorf(apicode.InvalidBody, "task_binding does not prove this task for this issue's team. Nothing was recorded.")
		}
		if err != nil {
			return roleFailureTask{}, err
		}
		return launch.record(input.Task), nil
	}
	if input.Task == "" || roleFailureShortTask.MatchString(input.Task) {
		return roleFailureTask{value: input.Task}, nil
	}
	var local bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from workflow_task_slots where issue_key = $1 and task_key = $2
	)`, issue, input.Task).Scan(&local); err != nil {
		return roleFailureTask{}, err
	}
	rows, err := tx.Query(ctx, `select l.binding_id::text, a.issue_key <> $1`+roleFailureLaunches+` limit 2`,
		issue, input.Task, project)
	if err != nil {
		return roleFailureTask{}, err
	}
	launches, err := pgx.CollectRows(rows, pgx.RowToStructByPos[roleFailureLaunch])
	if err != nil {
		return roleFailureTask{}, err
	}
	switch {
	case len(launches) == 1 && (!local || !launches[0].Outside):
		return launches[0].record(input.Task), nil
	case len(launches) > 0:
		return roleFailureTask{}, core.Errorf(apicode.RunReportConflict, "task needs its launch binding: more than one task or launch could have failed. Nothing was recorded.")
	case local:
		return roleFailureTask{value: input.Task}, nil
	default:
		return roleFailureTask{}, core.Errorf(apicode.InvalidBody, "task is neither a short task id nor a retained workflow slot of this issue or its team. Nothing was recorded.")
	}
}

// A resolved binding already proves the task. The report's process generation is independent of
// the workflow launch ordinal, and a bound failure with no public task is not a taskless report.
func storedRoleFailure(ctx context.Context, q core.Queryer, issue, binding string, failure model.IssueRoleFailedEventPayload) (roleFailureRecorded, bool, error) {
	recorded := roleFailureRecorded{Issue: issue}
	var payload []byte
	err := q.QueryRow(ctx, `
		select id, seq, created_at, payload from events
		where issue_key = $1 and type = $2 and payload->>'kind' = $3 and payload->>'role' = $4
			and (payload->>'launch')::bigint = $6
			and case
				when $7 <> '' then exists (select 1 from issue_role_failure_occurrences
					where issue_key = $1 and occurrence_id = nullif($7, '')::uuid and event_id = events.id)
				else coalesce(payload->>'task', '') = $5 and not exists
					(select 1 from issue_role_failure_occurrences where event_id = events.id)
			end
		order by seq limit 1
	`, issue, model.IssueRoleFailedEventType, failure.Kind, failure.Role, failure.Task, failure.Launch, binding).
		Scan(&recorded.EventID, &recorded.Seq, &recorded.CreatedAt, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return roleFailureRecorded{}, false, nil
	}
	if err != nil {
		return roleFailureRecorded{}, false, fmt.Errorf("read the agent failures of %s: %w", issue, err)
	}
	if err := json.Unmarshal(payload, &recorded.Failure); err != nil {
		return roleFailureRecorded{}, false, fmt.Errorf("read the agent failure of event %d: %w", recorded.EventID, err)
	}
	return recorded, true, nil
}

// recordRoleFailure appends an issue.role_failed event or returns the existing receipt. The
// issue's owner lock covers both the event and its private association with a workflow launch.
func (s *Server) recordRoleFailure(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	input := core.V2Body[roleFailureInput](r)
	writer, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.TaskBinding == "" {
		decoded, _ := core.DecodedV2(r)
		for name := range decoded.Members {
			if strings.EqualFold(name, "task_binding") {
				core.WriteError(w, r, apicode.InvalidBody, "task_binding must be a nonzero UUID. Nothing was recorded.")
				return
			}
		}
	}
	if refusal := roleFailureRefusal(key, input); refusal != "" {
		core.WriteError(w, r, apicode.InvalidBody, refusal+". Nothing was recorded.")
		return
	}
	var issue, project string
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return lockFoundIssueAndRead(ctx, tx, key, `select i.key, i.project_key from issues i where i.key = $1`, &issue, &project)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeRoleHoldersIssueNotFound(w, r, key)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	failure := model.IssueRoleFailedEventPayload{
		Key: issue, Kind: input.Kind, Role: input.Role, Task: input.Task, Session: input.Session,
		Cause: input.Cause, Detail: input.Detail, Launch: input.Launch, At: input.At.UTC(),
	}
	if input.TaskBinding == "" && s.answerStoredRoleFailure(w, r, tx, issue, "", failure) {
		return
	}
	task, err := roleFailureTaskRecord(r.Context(), tx, issue, project, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	failure.Task = task.value
	if task.outside {
		failure.Detail = ""
	}
	if task.binding != "" && s.answerStoredRoleFailure(w, r, tx, issue, task.binding, failure) {
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, model.IssueRoleFailed.New(
		core.IssueOwner(issue).Event(writer.Actor), writer.Actor, failure))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if task.binding != "" {
		if _, err := tx.Exec(r.Context(), `insert into issue_role_failure_occurrences (event_id, issue_key, occurrence_id)
			values ($1, $2, $3::uuid)`, event.ID, issue, task.binding); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	routing.WriteJSON(w, http.StatusCreated, roleFailureRecorded{
		Issue: issue, EventID: event.ID, Seq: event.Seq, CreatedAt: event.CreatedAt, Failure: failure,
	})
}

func (s *Server) answerStoredRoleFailure(w http.ResponseWriter, r *http.Request, tx pgx.Tx, issue, binding string, failure model.IssueRoleFailedEventPayload) bool {
	stored, found, err := storedRoleFailure(r.Context(), tx, issue, binding, failure)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if found {
		routing.WriteJSON(w, http.StatusOK, stored)
	}
	return found
}
