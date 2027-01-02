package issues

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	checkInNotOwnerRefusal   = apicode.Refusal{Condition: apicode.CheckInOfAnotherPerson, Code: apicode.CheckInNotOwner}
	issuePartNotAloneRefusal = apicode.Refusal{Condition: apicode.IssuePartNotAlone, Code: apicode.InvalidBody}
)

func issuePartRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		issuePartNotAloneRefusal, core.ValueInvalidRefusal, core.ValuePastBoundRefusal, checkInNotOwnerRefusal,
		core.JSONBodyInvalidRefusal,
		{Condition: apicode.MilestoneMissing, Code: apicode.MilestoneNotFound},
		{Condition: apicode.MilestoneInputInvalid, Code: apicode.MilestoneInput},
		{Condition: apicode.MilestoneTaskAlreadyHeld, Code: apicode.MilestoneTaskConflict},
		{Condition: apicode.MilestoneIssueAlreadyHeld, Code: apicode.MilestoneIssueConflict},
		core.AskMissingRefusal,
		legionkit.RunReportForbiddenRefusal,
		legionkit.RunReportConflictRefusal,
	}
}

// CheckInInput is the member check_in of a PATCH of an issue: the check-in to turn on, or the
// changes of the issue's check-in.
type CheckInInput struct {
	ThreadID      *string `json:"thread_id,omitempty" description:"A comment of the issue: the check-in takes the thread that holds it. Required to turn a check-in on; a comment of another thread moves the check-in there."`
	SessionID     *string `json:"session_id,omitempty" description:"The agent session that gets the prompt. Required to turn a check-in on; a change moves the check-in to another session."`
	Prompt        *string `json:"prompt,omitempty" minLength:"1" maxLength:"4000" description:"The prompt, 1 to 4000 characters: an empty one is 400 INVALID_INPUT, a longer one 400 CAP_EXCEEDED. A check-in turned on without one takes the default prompt."`
	IntervalHours *int    `json:"interval_hours,omitempty" enum:"1,2,4,12,24" description:"Hours between reminders: 1, 2, 4, 12 or 24. A check-in turned on without one comes every 2 hours."`
	State         *string `json:"state,omitempty" enum:"active,paused" description:"active or paused. A resume starts a new interval from now."`
}

// IssueCheckInAnswer is the answer of a PATCH of an issue whose body holds check_in.
type IssueCheckInAnswer struct {
	model.Issue
	CheckIn json.RawMessage `json:"check_in" required:"true"`
}

const checkInPatchText = " check_in writes a part of the issue and goes alone in the body, with actor " +
	"at most: any other member beside it is 400 INVALID_BODY, which names that member. It answers 200 " +
	"the issue as this route answers it, without advice, and " + CheckInMemberText + ". A caller who may not read " +
	"the issue is 404 ISSUE_NOT_FOUND whatever the body holds, and a credential bound to other projects 403 PROJECT_SCOPE. " +
	"check_in, with a person's credential (else 403 OAUTH_SCOPE_REQUIRED naming person), turns on, changes, moves, " +
	"pauses or resumes the issue's check-in: the named agent session is due the prompt every interval_hours in one " +
	"comment thread of the issue, and an issue has one check-in that is not removed. thread_id names a comment of " +
	"the issue, and the check-in takes the thread that holds it. With no check-in, check_in names thread_id and " +
	"session_id and the write turns one on: the caller becomes its owner and takes part in the thread, where a post " +
	"that was unread stays unread, and a check-in with no prompt or interval_hours takes the default prompt and comes " +
	"every 2 hours. With a check-in, only its owner writes; anyone else is 403 CHECK_IN_NOT_OWNER, also a person " +
	"whose turn-on another person's turn-on at the same moment beat. Dispatch checks check_in before the owner, so " +
	"a check_in that is 400 INVALID_INPUT or CAP_EXCEEDED for the owner is so for anyone else too, and checks " +
	"thread_id after the owner, so a thread_id that is 400 INVALID_INPUT for the owner is 403 " +
	"CHECK_IN_NOT_OWNER for anyone else. A thread_id of another thread moves the check-in: the check-in of the old " +
	"thread is removed and keeps its reminders there, and a new one, with a new id, starts in the new thread with " +
	"the session, prompt, interval_hours and state that check_in gives, else the old ones, its next due time one " +
	"interval after the move, and no former reminder counted toward its silence. Any other check_in changes " +
	"session_id, prompt, interval_hours or state: a resume starts a new interval from now, and a change of the " +
	"session, prompt or interval keeps the start of the interval, so the next due time moves with the interval. " +
	"session_id names a session Dispatch knows from its roster or history, or one the Envoy listener lists now, else " +
	"400 INVALID_INPUT; a session the caller may not see answers as one nobody knows, and so does one " +
	"that a limited member names and whose logins never named the issue's project. check_in null removes the " +
	"check-in, its owner alone: the check-in keeps its row as removed, so its reminders stay in its thread, and a " +
	"person may turn on a new one; where the issue has none, the write changes nothing and answers check_in null. " +
	"Each change appends one check_in.changed (created, moved, agent, settings, paused, resumed or removed), and a " +
	"check_in that changes nothing writes nothing. 400 INVALID_INPUT where thread_id names no comment of " +
	"the issue, a comment of an ask's thread, of a thread with no first comment, or of a thread whose first comment " +
	"is deleted, where no answer can be posted. A delete of the first comment of the check-in's thread removes the " +
	"check-in. An Idempotency-Key's kept answer is given again only to a caller who may still read the issue."

type issuePart struct {
	member       string
	caller       func(model.Actor) error
	write        func(*Server, http.ResponseWriter, *http.Request, json.RawMessage)
	judgeSuccess func(*Server, context.Context, []byte) ([]byte, error)
}

var issueParts = []issuePart{
	{member: "milestones", write: (*Server).patchMilestones, judgeSuccess: (*Server).keptMilestonesSeen},
	{member: "check_in", caller: checkInCaller, write: (*Server).patchCheckIn, judgeSuccess: (*Server).keptCheckInSeen},
}

func (s *Server) keyedIssuePart(part issuePart) core.KeyedRoute {
	route := core.KeyedRoute{ReadsRow: func(w http.ResponseWriter, r *http.Request) bool {
		refused := &core.ReplayedRefusal{ResponseWriter: w}
		caller, _, ok := s.AdmittedCaller(refused, r)
		if !ok {
			return false
		}
		if part.caller != nil {
			if err := part.caller(caller); err != nil {
				s.WriteHandlerError(refused, r, err)
				return false
			}
		}
		ctx, _, err := core.SnapshotViewerOf(r.Context(), s.Deps.Store.Pool)
		if err != nil && !errors.Is(err, core.ErrNoRequestViewer) {
			s.WriteHandlerError(refused, r, err)
			return false
		}
		return s.RequireCallerReads(refused, r.WithContext(ctx), missingCheckInIssue(), core.ProjectPathIssueForAPI)
	}}.JudgingKeptSuccess(func(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
		judged, err := part.judgeSuccess(s, r.Context(), stored)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		return judged, true
	})
	if part.member == "milestones" {
		return route.WithReplyVersion("milestone-waits-v1")
	}
	return route
}

func (s *Server) keptCheckInSeen(ctx context.Context, stored []byte) ([]byte, error) {
	start, end, found := core.TopLevelMember(stored, "check_in")
	if !found {
		return stored, nil
	}
	checkIn := stored[start:end]
	var view struct {
		SessionID    string `json:"session_id"`
		SessionTitle string `json:"session_title"`
	}
	if err := json.Unmarshal(checkIn, &view); err != nil {
		return nil, fmt.Errorf("decode a kept check-in: %w", err)
	}
	if view.SessionTitle == "" && !core.NamesDaemonSession(view.SessionID) {
		return stored, nil
	}
	judged := stored
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		blank := func(member string) {
			if start, end, held := core.TopLevelMember(checkIn, member); held {
				checkIn = slices.Concat(checkIn[:start], []byte(`""`), checkIn[end:])
			}
		}
		if visibleCheckInSessionID(viewer, view.SessionID) != view.SessionID {
			blank("session_id")
		} else {
			if view.SessionTitle == "" {
				return nil
			}
			seen, err := s.ProjectVisibleSessions(ctx, tx, []string{view.SessionID}, viewer)
			if err != nil {
				return err
			}
			if seen[view.SessionID] {
				return nil
			}
		}
		blank("session_title")
		judged = slices.Concat(stored[:start], checkIn, bytes.TrimRight(stored[end:], " \t\r\n"))
		return nil
	})
	if errors.Is(err, core.ErrNoRequestViewer) {
		return stored, nil
	}
	if err != nil {
		return nil, err
	}
	return judged, nil
}

func checkInCaller(caller model.Actor) error {
	return core.RouteScopeRefusal(caller.Credential, core.RouteScopeSet{model.ScopePerson})
}

func issuePartIn(members map[string]json.RawMessage) (issuePart, json.RawMessage, bool) {
	names := slices.Sorted(maps.Keys(members))
	for _, part := range issueParts {
		for _, member := range names {
			if strings.EqualFold(member, part.member) {
				return part, members[member], true
			}
		}
	}
	return issuePart{}, nil, false
}

func issuePartOf(r *http.Request) (issuePart, json.RawMessage, bool) {
	decoded, ok := core.DecodedV2(r)
	if !ok {
		return issuePart{}, nil, false
	}
	return issuePartIn(decoded.Members)
}

// RefuseIssuePartSiblings checks a part that has no additional caller rule before decoding its siblings.
func RefuseIssuePartSiblings(members map[string]json.RawMessage) error {
	if part, _, ok := issuePartIn(members); ok && part.caller == nil {
		return issuePartAlone(members, part.member)
	}
	return nil
}

func issuePartAlone(members map[string]json.RawMessage, part string) error {
	spelled := ""
	for _, member := range slices.Sorted(maps.Keys(members)) {
		switch {
		case strings.EqualFold(member, "actor"):
		case !strings.EqualFold(member, part):
			return core.Errorf(apicode.InvalidBody, "%s goes alone in the body, with actor at most, and the body holds %s beside it: send %s in a request of its own", part, member, member)
		case spelled != "":
			return core.Errorf(apicode.InvalidBody, "the body holds %s twice, as %s and as %s: send it once", part, spelled, member)
		default:
			spelled = member
		}
	}
	return nil
}

func requireIssuePartAlone(r *http.Request, part string) error {
	decoded, _ := core.DecodedV2(r)
	return issuePartAlone(decoded.Members, part)
}

func checkInInputError(format string, args ...any) error {
	return core.Errorf(apicode.InvalidInput, format, args...)
}

func decodeIssuePart(raw json.RawMessage, into any) error {
	if err := json.Unmarshal(raw, into); err != nil {
		return core.InvalidJSONBody(err)
	}
	return nil
}

func (input CheckInInput) validate() error {
	if input.ThreadID == nil && input.SessionID == nil && input.Prompt == nil && input.IntervalHours == nil && input.State == nil {
		return checkInInputError("check_in names none of thread_id, session_id, prompt, interval_hours and state")
	}
	if input.SessionID != nil && !native.ValidNativeSessionID(*input.SessionID) {
		return checkInInputError("session_id %q is no session id that Envoy routes: 1 to %d bytes of letters, digits, -, /, _ and =",
			*input.SessionID, native.NativeSessionIDMaxBytes)
	}
	if input.State != nil && *input.State != model.CheckInStateActive && *input.State != model.CheckInStatePaused {
		return checkInInputError("state is %q, and a check-in is active or paused", *input.State)
	}
	if input.Prompt != nil {
		switch n := utf8.RuneCountInString(*input.Prompt); {
		case n < 1:
			return checkInInputError("prompt is empty, and a prompt holds 1 to %d characters", checkins.MaxPromptLength)
		case n > checkins.MaxPromptLength:
			return core.Errorf(apicode.CapExceeded, "prompt holds %d characters, and a prompt holds 1 to %d", n, checkins.MaxPromptLength)
		}
	}
	if input.IntervalHours != nil && !checkins.ValidInterval(*input.IntervalHours) {
		return checkInInputError("interval_hours is %d, and a check-in comes every 1, 2, 4, 12 or 24 hours", *input.IntervalHours)
	}
	return nil
}

func (s *Server) requireKnownSession(ctx context.Context, w http.ResponseWriter, issueKey string, input CheckInInput) error {
	if input.SessionID == nil {
		return nil
	}
	sessionID := *input.SessionID
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, []string{sessionID}, nil)
	if err != nil {
		return err
	}
	unknown := checkInInputError("session_id %q names no session Dispatch knows", sessionID)
	if !visibility.Seen[sessionID] {
		return unknown
	}
	if viewer, limited := core.RestrictedPersonViewer(ctx); limited {
		project, _, err := core.IssueProject(ctx, s.Deps.Store.Pool, issueKey)
		if err != nil {
			return fmt.Errorf("read the project of %s: %w", issueKey, err)
		}
		reaches, err := access.WriterReachesSession(ctx, s.Deps.Store.Pool, viewer, sessionID, project)
		if err != nil {
			return err
		}
		if !reaches {
			return unknown
		}
	}
	known, err := apiaccess.Of(s.Server).KnownSessions(ctx, []string{sessionID})
	if err != nil {
		return err
	}
	if len(known) != 0 {
		return nil
	}
	if s.Deps.Envoy != nil {
		for _, session := range s.ListRouteRoster(ctx).Sessions {
			if session.SessionID == sessionID {
				return nil
			}
		}
	}
	return unknown
}

func (s *Server) checkInTx(r *http.Request, issueKey string, actor model.Actor) (pgx.Tx, error) {
	credential, err := core.CredentialArgumentIn(r.Context())
	if err != nil {
		return nil, err
	}
	return s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := s.Deps.Events.LockOwners(ctx, tx, core.IssueOwner(issueKey).Event(actor)); err != nil {
			return err
		}
		return core.IssueNotFoundOf(findVisibleIssue(ctx, tx, issueKey, credential), issueKey)
	})
}

func findVisibleIssue(ctx context.Context, q core.Queryer, issueKey string, credential []byte) error {
	defer core.AuthTimeOf(ctx).Span()()
	var found int
	return q.QueryRow(ctx, `select 1 from public.issues i where i.key = $1 and `+
		access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2")), issueKey, credential).Scan(&found)
}

func missingCheckInIssue() error {
	code, message := apiaccess.SightNotFound(core.ProjectPathIssueForAPI, nil)
	return core.Errorf(code, "%s", message)
}

func (s *Server) checkInThread(ctx context.Context, q core.Queryer, issueKey, commentID string) (string, error) {
	offTheIssue := checkInInputError("thread_id %s names no comment of %s, and a check-in belongs to a comment thread of its issue", commentID, issueKey)
	canonical, valid := access.CanonicalID(commentID)
	if !valid {
		return "", offTheIssue
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, q, canonical)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && (comment.IssueKey == nil || *comment.IssueKey != issueKey):
		return "", offTheIssue
	case err != nil:
		return "", err
	}
	root, askID, err := conversationkit.ThreadRootOf(ctx, q, canonical)
	switch {
	case err != nil:
		return "", err
	case askID != "":
		return "", checkInInputError("comment %s is in the thread of ask %s, and a check-in belongs to a comment thread", commentID, askID)
	case root == "":
		return "", checkInInputError("comment %s's thread reaches no first comment", commentID)
	}
	var deleted bool
	if err := q.QueryRow(ctx, `select deleted_at is not null from comments where id = $1`, root).Scan(&deleted); err != nil {
		return "", fmt.Errorf("read the first comment %s of comment %s's thread: %w", root, commentID, err)
	}
	if deleted {
		return "", checkInInputError("the first comment %s of comment %s's thread is deleted, so no answer can be posted in that thread", root, commentID)
	}
	return root, nil
}

func (s *Server) patchCheckIn(w http.ResponseWriter, r *http.Request, raw json.RawMessage) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	key, ctx := r.PathValue("key"), r.Context()
	var input CheckInInput
	removal := string(raw) == "null"
	err := requireIssuePartAlone(r, "check_in")
	if err == nil && !removal {
		err = decodeIssuePart(raw, &input)
	}
	if err == nil && !removal {
		err = input.validate()
	}
	if err == nil && !removal {
		err = s.requireKnownSession(ctx, w, key, input)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := s.checkInTx(r, key, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	core.MarkReadCheckPassed(ctx)
	login, now := model.CanonicalLogin(actor.ID), s.CheckInClock().Now()
	row, found, err := core.LiveCheckInOf(ctx, tx, key)
	if err == nil && found && row.OwnerLogin != login {
		err = core.Errorf(apicode.CheckInNotOwner, "only %s, who turned on the check-in of %s, changes or removes it", row.OwnerLogin, key)
	}
	thread := ""
	if err == nil && input.ThreadID != nil {
		thread, err = s.checkInThread(ctx, tx, key, *input.ThreadID)
	}
	var changes []model.CheckInChangedPayload
	switch {
	case err != nil:
	case removal && !found:
	case removal:
		changes, err = removeCheckIn(ctx, tx, row, now)
	case !found:
		changes, err = startCheckIn(ctx, tx, key, thread, login, input, now)
	case thread != "" && thread != row.ThreadID:
		changes, err = moveCheckIn(ctx, tx, row, thread, input, now)
	default:
		changes, err = changeCheckIn(ctx, tx, &row, input, now)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events, err := s.AppendCheckInChanges(ctx, tx, actor, key, changes...)
	var checkIn json.RawMessage
	if err == nil {
		checkIn, err = s.IssueCheckInMember(ctx, tx, key)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, events...)
	s.answerCheckInWrite(w, r, key, checkIn)
}

func applyCheckInInput(row *checkins.Row, input CheckInInput) {
	if input.SessionID != nil {
		row.SessionID = *input.SessionID
	}
	if input.State != nil {
		row.State = *input.State
	}
	if input.Prompt != nil {
		row.Prompt = *input.Prompt
	}
	if input.IntervalHours != nil {
		row.IntervalHours = *input.IntervalHours
	}
}

func removeCheckIn(ctx context.Context, tx pgx.Tx, row checkins.Row, now time.Time) ([]model.CheckInChangedPayload, error) {
	if _, err := tx.Exec(ctx, core.RemoveCheckInSQL, row.ID, now); err != nil {
		return nil, fmt.Errorf("remove check-in %s: %w", row.ID, err)
	}
	row.State = model.CheckInStateRemoved
	return []model.CheckInChangedPayload{core.CheckInChange(row, model.CheckInChangeRemoved, "")}, nil
}

func startCheckIn(ctx context.Context, tx pgx.Tx, issueKey, thread, login string, input CheckInInput, now time.Time) ([]model.CheckInChangedPayload, error) {
	if thread == "" || input.SessionID == nil {
		return nil, checkInInputError("%s has no check-in, and turning one on names thread_id and session_id", issueKey)
	}
	row := checkins.Row{
		IssueKey: issueKey, ThreadID: thread, OwnerLogin: login, State: model.CheckInStateActive,
		Prompt: checkins.DefaultPrompt, IntervalHours: checkins.DefaultIntervalHours,
	}
	applyCheckInInput(&row, input)
	row, err := insertCheckIn(ctx, tx, row, now)
	if err != nil {
		return nil, err
	}
	return []model.CheckInChangedPayload{core.CheckInChange(row, model.CheckInChangeCreated, "")}, nil
}

func moveCheckIn(ctx context.Context, tx pgx.Tx, old checkins.Row, thread string, input CheckInInput, now time.Time) ([]model.CheckInChangedPayload, error) {
	if _, err := tx.Exec(ctx, core.RemoveCheckInSQL, old.ID, now); err != nil {
		return nil, fmt.Errorf("end check-in %s in thread %s: %w", old.ID, old.ThreadID, err)
	}
	next := old
	next.ThreadID = thread
	applyCheckInInput(&next, input)
	row, err := insertCheckIn(ctx, tx, next, now)
	if err != nil {
		return nil, err
	}
	previous := ""
	if row.SessionID != old.SessionID {
		previous = old.SessionID
	}
	change := core.CheckInChange(row, model.CheckInChangeMoved, previous)
	change.PreviousThreadID = old.ThreadID
	return []model.CheckInChangedPayload{change}, nil
}

func insertCheckIn(ctx context.Context, tx pgx.Tx, row checkins.Row, now time.Time) (checkins.Row, error) {
	var id string
	if err := tx.QueryRow(ctx, `insert into check_ins (issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at, event_id_before_creation)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $8, $8, coalesce((select max(id) from events), 0)) returning id::text`,
		row.IssueKey, row.ThreadID, row.OwnerLogin, row.SessionID, row.Prompt, row.IntervalHours, row.State, now).Scan(&id); err != nil {
		return checkins.Row{}, fmt.Errorf("turn on a check-in on thread %s: %w", row.ThreadID, err)
	}
	if _, err := tx.Exec(ctx, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values (user_threads_login($1), $2, 'comment', (select project_key from issues where key = $3), $3, clock_timestamp())
		on conflict (login, thread_id) do nothing`, row.OwnerLogin, row.ThreadID, row.IssueKey); err != nil {
		return checkins.Row{}, fmt.Errorf("record %s's place in thread %s: %w", row.OwnerLogin, row.ThreadID, err)
	}
	return checkins.LoadForUpdate(ctx, tx, id)
}

func changeCheckIn(ctx context.Context, tx pgx.Tx, row *checkins.Row, input CheckInInput, now time.Time) ([]model.CheckInChangedPayload, error) {
	var changes []model.CheckInChangedPayload
	if input.SessionID != nil && *input.SessionID != row.SessionID {
		previous := row.SessionID
		row.SessionID = *input.SessionID
		changes = append(changes, core.CheckInChange(*row, model.CheckInChangeAgent, previous))
	}
	if input.Prompt != nil && *input.Prompt != row.Prompt || input.IntervalHours != nil && *input.IntervalHours != row.IntervalHours {
		applyCheckInInput(row, CheckInInput{Prompt: input.Prompt, IntervalHours: input.IntervalHours})
		changes = append(changes, core.CheckInChange(*row, model.CheckInChangeSettings, ""))
	}
	if input.State != nil && *input.State != row.State {
		row.State = *input.State
		change := model.CheckInChangePaused
		if row.State == model.CheckInStateActive {
			change, row.AnchorAt = model.CheckInChangeResumed, now
		}
		changes = append(changes, core.CheckInChange(*row, change, ""))
	}
	if len(changes) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `update check_ins set session_id = $2, state = $3, anchor_at = $4, prompt = $5, interval_hours = $6,
			updated_at = $7, session_since = case when session_id = $2 then session_since else clock_timestamp() end
		where id = $1`, row.ID, row.SessionID, row.State, row.AnchorAt, row.Prompt, row.IntervalHours, now); err != nil {
		return nil, fmt.Errorf("change check-in %s: %w", row.ID, err)
	}
	for index := range changes {
		changes[index].State = row.State
	}
	return changes, nil
}

func (s *Server) answerCheckInWrite(w http.ResponseWriter, r *http.Request, key string, checkIn json.RawMessage) {
	parts, err := s.ReadIssueParts(r.Context(), s.RequestReader(r), key, IssueReadParts{Artifacts: IssueArtifactsUnread})
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.IssueNotFoundV2(key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, IssueCheckInAnswer{Issue: parts.Issue, CheckIn: checkIn})
}
