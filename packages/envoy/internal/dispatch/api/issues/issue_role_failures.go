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
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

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

// roleFailureTaskMax is the most bytes of the task an agent failure names: a block address of a plan
// document, at most graphstore.MaxAddressBytes, with the version or generation around it.
const roleFailureTaskMax = 2048

var roleFailureCause = regexp.MustCompile(roleFailureCausePattern)

// roleFailureInput is the body of POST /api/v2/issues/{key}/role-failures: one failure of an agent of
// one of the issue's roles, as the issue's Legion daemon saw it.
type roleFailureInput struct {
	Kind      string       `json:"kind" required:"true" enum:"start_failed,process_lost"`
	Role      string       `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Task      string       `json:"task" maxLength:"2048"`
	TaskIssue string       `json:"task_issue" pattern:"^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$"`
	Session   string       `json:"session" maxLength:"256"`
	Cause     string       `json:"cause" required:"true" pattern:"^[a-z][a-z0-9_]{0,63}$"`
	Detail    string       `json:"detail" maxLength:"2000"`
	Launch    int64        `json:"launch" required:"true" minimum:"1"`
	At        time.Time    `json:"at" required:"true"`
	Actor     *model.Actor `json:"actor"`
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
	case len(input.Task) > roleFailureTaskMax || strings.ContainsFunc(input.Task, unicode.IsControl):
		return fmt.Sprintf("task %q is no task: a task is the id or the key of a task, at most %d bytes with no control character",
			input.Task, roleFailureTaskMax)
	case input.TaskIssue != "" && input.Task == "":
		return fmt.Sprintf("task_issue %s names no task: send the task of that issue beside it", input.TaskIssue)
	case input.TaskIssue != "" && !text.IsIssueKey(input.TaskIssue):
		return fmt.Sprintf("task_issue %q is no issue key", input.TaskIssue)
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

// outsideTaskTaken reports whether a team of issue took task of the issue owner, which holds it.
func outsideTaskTaken(ctx context.Context, q core.Queryer, issue, owner, task string) (bool, error) {
	var taken bool
	if err := q.QueryRow(ctx, `
		select exists(select 1 from workflow_task_attempts
			where issue_key = $1 and task_key = $2 and task->>'team_issue' = $3)
	`, owner, task, issue).Scan(&taken); err != nil {
		return false, fmt.Errorf("read the attempts of task %q of %s: %w", task, owner, err)
	}
	return taken, nil
}

// storedRoleFailure reads the issue.role_failed event of issue that holds the failure of role and
// task of task issue at launch of kind, with found false where the issue holds none.
func storedRoleFailure(ctx context.Context, q core.Queryer, issue string, failure model.IssueRoleFailedEventPayload) (roleFailureRecorded, bool, error) {
	recorded := roleFailureRecorded{Issue: issue}
	var payload []byte
	err := q.QueryRow(ctx, `
		select id, seq, created_at, payload from events
		where issue_key = $1 and type = $2 and payload->>'kind' = $3 and payload->>'role' = $4
			and coalesce(payload->>'task', '') = $5 and coalesce(payload->>'task_issue', '') = $6
			and (payload->>'launch')::bigint = $7
		order by seq limit 1
	`, issue, model.IssueRoleFailedEventType, failure.Kind, failure.Role, failure.Task, failure.TaskIssue, failure.Launch).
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

// recordRoleFailure appends one issue.role_failed on the issue for the failure its daemon sent,
// under the issue's owner lock, and answers 201 with it. A failure of the same role, task, task issue,
// launch and kind that the issue already holds appends nothing and answers 200 with the event that
// holds it, so a daemon that sends a failure again, after a lost answer or a restart, records it once.
// A task issue other than the issue is refused unless a team of the issue took that task of it.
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
	if refusal := roleFailureRefusal(key, input); refusal != "" {
		core.WriteError(w, r, apicode.InvalidBody, refusal+". Nothing was recorded.")
		return
	}
	var issue string
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return lockFoundIssueAndRead(ctx, tx, key, `select i.key from issues i where i.key = $1`, &issue)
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
	if input.TaskIssue != issue {
		failure.TaskIssue = input.TaskIssue
	}
	if failure.TaskIssue != "" {
		taken, err := outsideTaskTaken(r.Context(), tx, issue, failure.TaskIssue, failure.Task)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !taken {
			core.WriteError(w, r, apicode.InvalidBody, fmt.Sprintf("task %q of %s is no task that a team of %s took. Nothing was recorded.",
				failure.Task, failure.TaskIssue, issue))
			return
		}
	}
	stored, found, err := storedRoleFailure(r.Context(), tx, issue, failure)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if found {
		routing.WriteJSON(w, http.StatusOK, stored)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, model.IssueRoleFailed.New(
		core.IssueOwner(issue).Event(writer.Actor), writer.Actor, failure))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
