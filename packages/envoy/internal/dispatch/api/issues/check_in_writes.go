package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	checkInNotOwnerRefusal     = apicode.Refusal{Condition: apicode.CheckInOfAnotherPerson, Code: apicode.CheckInNotOwner}
	checkInIDUnknownRefusal    = apicode.Refusal{Condition: apicode.CheckInIDUnknown, Code: apicode.CheckInNotFound}
	checkInOtherSessionRefusal = apicode.Refusal{Condition: apicode.CheckInOfAnotherSession, Code: apicode.CheckInOtherSession}
	checkInRemovedRefusal      = apicode.Refusal{Condition: apicode.CheckInRemovedNow, Code: apicode.CheckInRemoved}
	checkInPausedRefusal       = apicode.Refusal{Condition: apicode.CheckInPausedNow, Code: apicode.CheckInPaused}
	checkInNotDueRefusal       = apicode.Refusal{Condition: apicode.CheckInEarly, Code: apicode.CheckInNotDue}
	issuePartNotAloneRefusal   = apicode.Refusal{Condition: apicode.IssuePartNotAlone, Code: apicode.InvalidBody}
)

func issuePartRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		issuePartNotAloneRefusal, core.ValueInvalidRefusal, core.ValuePastBoundRefusal, checkInNotOwnerRefusal, checkInIDUnknownRefusal, checkInOtherSessionRefusal, checkInRemovedRefusal, checkInPausedRefusal, checkInNotDueRefusal,
		{Condition: apicode.MilestoneMissing, Code: apicode.MilestoneNotFound},
		{Condition: apicode.MilestoneInputInvalid, Code: apicode.MilestoneInput},
		{Condition: apicode.MilestoneTaskAlreadyHeld, Code: apicode.MilestoneTaskConflict},
		legionkit.RunReportForbiddenRefusal,
		legionkit.RunReportConflictRefusal,
	}
}

var checkInReminderCaller = core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.CheckInOtherSession}

// CheckInInput is the member check_in of a PATCH of an issue: the check-in to turn on, or the
// changes of the issue's check-in.
type CheckInInput struct {
	ThreadID      *string `json:"thread_id,omitempty" description:"A comment of the issue: the check-in takes the thread that holds it. Required to turn a check-in on; a comment of another thread moves the check-in there."`
	SessionID     *string `json:"session_id,omitempty" description:"The agent session that gets the prompt. Required to turn a check-in on; a change moves the check-in to another session."`
	Prompt        *string `json:"prompt,omitempty" minLength:"1" maxLength:"4000" description:"The prompt, 1 to 4000 characters: an empty one is 400 INVALID_INPUT, a longer one 400 CAP_EXCEEDED. A check-in turned on without one takes the default prompt."`
	IntervalHours *int    `json:"interval_hours,omitempty" enum:"[1,2,4,12,24]" description:"Hours between reminders: 1, 2, 4, 12 or 24. A check-in turned on without one comes every 2 hours."`
	State         *string `json:"state,omitempty" enum:"active,paused" description:"active or paused. A resume starts a new interval from now."`
}

// CheckInReminderInput is the member check_in_reminder of a PATCH of an issue: the reminder that
// the session the check-in names records.
type CheckInReminderInput struct {
	CheckInID string     `json:"check_in_id" required:"true" description:"The id of the issue's check-in, as check_in.id reads."`
	DueAt     *time.Time `json:"due_at" required:"true" description:"The due time the reminder is for, as check_in.next_due_at or a CHECK_IN_NOT_DUE refusal reads it. Dispatch compares the two instants, so send it back as it reads, microseconds and all."`
}

// CheckInReminderRecord is a reminder that Dispatch recorded, as the answer's member
// check_in_reminder gives it.
type CheckInReminderRecord struct {
	ID         string    `json:"id" description:"The ID of the check_in.reminded event as decimal text."`
	DueAt      time.Time `json:"due_at" description:"The due time the reminder answers: one interval after the start of the interval it ends."`
	RecordedAt time.Time `json:"recorded_at" description:"Dispatch's check-in clock at the record; the next interval starts here."`
	Message    string    `json:"message" description:"The whole text for the agent session, which Dispatch composes: the thread's address, the command that answers in it, and the check-in's prompt when the reminder was recorded. Give it to the agent unchanged."`
	Repeated   bool      `json:"repeated" description:"repeated says that an earlier request recorded this reminder; of several processes of one session that each send an Idempotency-Key of their own, only the one that gets false shows it. A repeat under a key gives back that key's answer, so two processes that share a key can both get false."`
}

// IssueCheckInAnswer is the answer of a PATCH of an issue whose body holds check_in or
// check_in_reminder.
type IssueCheckInAnswer struct {
	model.Issue
	CheckIn         json.RawMessage        `json:"check_in" required:"true"`
	CheckInReminder *CheckInReminderRecord `json:"check_in_reminder,omitempty" description:"The reminder that the body's check_in_reminder recorded or, where it was recorded already, recorded before; absent for check_in."`
}

// CheckInNotDueBody is the body of a 409 CHECK_IN_NOT_DUE.
type CheckInNotDueBody struct {
	Code  string    `json:"code" enum:"CHECK_IN_NOT_DUE"`
	Error string    `json:"error"`
	DueAt time.Time `json:"due_at" description:"The check-in's due time now, by Dispatch's check-in clock. It can be past already where a change of the interval or a resume moved it: send the reminder again with this due_at, after due_at - now, at once where that is not positive."`
	Now   time.Time `json:"now" description:"Dispatch's check-in clock at the refusal: wait due_at - now, not a time of your own clock."`
}

const checkInPatchText = " check_in and check_in_reminder each write a part of the issue and go alone in the body, with actor " +
	"at most: any other member beside one of them is 400 INVALID_BODY, which names that member. Either answers 200 " +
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
	"400 INVALID_INPUT; a session the caller may not see answers as one nobody knows. check_in null removes the " +
	"check-in, its owner alone: the check-in keeps its row as removed, so its reminders stay in its thread, and a " +
	"person may turn on a new one; where the issue has none, the write changes nothing and answers check_in null. " +
	"Each change appends one check_in.changed (created, moved, agent, settings, paused, resumed or removed), and a " +
	"check_in that changes nothing writes nothing. 400 INVALID_INPUT where thread_id names no comment of " +
	"the issue, a comment of an ask's thread, of a thread with no first comment, or of a thread whose first comment " +
	"is deleted, where no answer can be posted. A delete of the first comment of the check-in's thread removes the " +
	"check-in. " +
	"check_in_reminder, {check_in_id, due_at}, both required (else 400 INVALID_INPUT), records that the agent " +
	"session gave itself the check-in's prompt for the due time that came, under a bearer credential by the session " +
	"the check-in names alone: it names itself in actor where its credential proves none, and a person's cookie or " +
	"another session is 403 CHECK_IN_OTHER_SESSION. due_at is the check-in's next_due_at as a read gave it, sent " +
	"back unchanged: Dispatch compares the two instants, which hold microseconds that a JavaScript Date drops. Where " +
	"due_at is the due time now and that time has come, the write records the reminder with the due time and the " +
	"prompt as text, starts the next interval at now, Dispatch's check-in clock, and appends check_in.reminded, " +
	"which reaches no subscriber and is a record of the issue that no issue owns, so it moves no unread mark and no " +
	"update time of the issue, and writes no comment: a session that starts after three due times passed gets one " +
	"reminder, and the next due time is one interval after it. Where due_at is the due time of the check-in's newest " +
	"reminder, which Dispatch recorded for this session, the write writes nothing and gives that reminder again, " +
	"the same id and message, so a repeat after a lost answer is safe. The answer then also holds check_in_reminder, " +
	"{id, due_at, recorded_at, message, repeated}, message the whole text for the agent, which Dispatch composes and " +
	"the session gives unchanged, and repeated false only in the answer to the request that recorded the reminder. " +
	"Any other due_at is 409 CHECK_IN_NOT_DUE, whose body has due_at, the due time now, " +
	"and now as members: wait due_at - now and send the reminder again with that due_at, at once where due_at is " +
	"past already, since a change of the interval or a resume moves the due time. A removed check-in is 409 " +
	"CHECK_IN_REMOVED, a closed issue 409 ISSUE_CLOSED and a paused check-in 409 CHECK_IN_PAUSED, a repeat " +
	"included, and an id the issue does not have is 404 CHECK_IN_NOT_FOUND. A credential naming one project that " +
	"does not name the issue's project is 403 PROJECT_SCOPE. An Idempotency-Key's kept answer is given again only " +
	"to a caller who may still read the issue and, for check_in_reminder, whom the check-in still names while it " +
	"is active on an open issue."

type issuePart struct {
	member        string
	caller        func(caller model.Actor, human bool) error
	write         func(s *Server, w http.ResponseWriter, r *http.Request, raw json.RawMessage)
	kept          func(s *Server, w http.ResponseWriter, r *http.Request, raw json.RawMessage, caller model.Actor, held core.HeldRequestKey) bool
	judgeSuccess  func(s *Server, ctx context.Context, stored []byte) ([]byte, error)
	hiddenAsFresh bool
}

var issueParts = []issuePart{
	{member: "milestones", write: (*Server).patchMilestones, judgeSuccess: (*Server).keptMilestonesSeen},
	{member: "check_in", caller: checkInCaller, write: (*Server).patchCheckIn, judgeSuccess: (*Server).keptCheckInSeen},
	{member: "check_in_reminder", caller: checkInReminderCallerRefusal, write: (*Server).patchCheckInReminder,
		kept: (*Server).keptCheckInReminder, hiddenAsFresh: true, judgeSuccess: (*Server).keptCheckInSeen},
}

func (s *Server) keyedIssuePart(part issuePart, raw json.RawMessage) core.KeyedRoute {
	return core.KeyedRoute{ServesKept: func(w http.ResponseWriter, r *http.Request, held core.HeldRequestKey) bool {
		refused := &core.ReplayedRefusal{ResponseWriter: w}
		caller, human, ok := s.AdmittedCaller(refused, r)
		if !ok {
			return false
		}
		if part.caller != nil {
			if err := part.caller(caller, human); err != nil {
				s.WriteHandlerError(refused, r, err)
				return false
			}
		}
		ctx, _, err := core.SnapshotViewerOf(r.Context(), s.Deps.Store.Pool)
		if err != nil && !errors.Is(err, core.ErrNoRequestViewer) {
			s.WriteHandlerError(refused, r, err)
			return false
		}
		sight := http.ResponseWriter(refused)
		if part.hiddenAsFresh {
			sight = w
		}
		if !s.RequireCallerReads(sight, r.WithContext(ctx), missingCheckInIssue(), core.ProjectPathIssueForAPI) {
			return false
		}
		return part.kept == nil || part.kept(s, refused, r, raw, caller, held)
	}}.JudgingKeptSuccess(func(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
		judged, err := part.judgeSuccess(s, r.Context(), stored)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		return judged, true
	})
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
	if view.SessionTitle == "" {
		return stored, nil
	}
	judged := stored
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		seen, err := s.ProjectVisibleSessions(ctx, tx, []string{view.SessionID}, viewer)
		if err != nil {
			return err
		}
		if titleStart, titleEnd, held := core.TopLevelMember(checkIn, "session_title"); held && !seen[view.SessionID] {
			judged = slices.Concat(stored[:start+titleStart], []byte(`""`), stored[start+titleEnd:])
		}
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

func checkInCaller(caller model.Actor, _ bool) error {
	return core.RouteScopeRefusal(caller.Credential, core.RouteScopeSet{model.ScopePerson})
}

func checkInReminderCallerRefusal(_ model.Actor, human bool) error {
	if human {
		return core.BearerRefusal(checkInReminderCaller)
	}
	return nil
}

func issuePartIn(members map[string]json.RawMessage) (issuePart, json.RawMessage, bool) {
	for _, part := range issueParts {
		for _, member := range slices.Sorted(maps.Keys(members)) {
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

func (s *Server) requireKnownSession(ctx context.Context, w http.ResponseWriter, input CheckInInput) error {
	if input.SessionID == nil {
		return nil
	}
	sessionID := *input.SessionID
	visibility, err := s.AgentRosterVisibility(ctx, w, []string{sessionID}, false)
	if err != nil {
		return err
	}
	unknown := checkInInputError("session_id %q names no session Dispatch knows", sessionID)
	if !visibility.Seen[sessionID] {
		return unknown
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
		err = s.requireKnownSession(ctx, w, input)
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
	s.answerCheckInWrite(w, r, key, checkIn, nil)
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

func (s *Server) answerCheckInWrite(w http.ResponseWriter, r *http.Request, key string, checkIn json.RawMessage, reminder *CheckInReminderRecord) {
	parts, err := s.ReadIssueParts(r.Context(), s.RequestReader(r), key, IssueReadParts{Artifacts: IssueArtifactsUnread})
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.IssueNotFoundV2(key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, IssueCheckInAnswer{Issue: parts.Issue, CheckIn: checkIn, CheckInReminder: reminder})
}

func checkInReminderOtherSession(id string) error {
	return core.Errorf(apicode.CheckInOtherSession, "check-in %s names another session, and only that session records its reminders", id)
}

func checkInReminderMissing(id string) error {
	return core.Errorf(apicode.CheckInNotFound, "the issue has no check-in with the id %s", id)
}

func canonicalCheckInReminderID(id string) (string, bool) {
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String(), true
	}
	return access.CanonicalID(id)
}

func reminderTargetMissing(ctx context.Context, q core.Queryer, issueKey, id string, credential []byte) error {
	err := findVisibleIssue(ctx, q, issueKey, credential)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return missingCheckInIssue()
	case err != nil:
		return err
	default:
		core.MarkReadCheckPassed(ctx)
		return checkInReminderMissing(id)
	}
}

var visibleCheckInReminder = checkins.RowFrom + ` where ci.issue_key = $3 and ci.id = $1 and ` +
	access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2"))

func decodeCheckInReminder(r *http.Request, raw json.RawMessage) (CheckInReminderInput, error) {
	var input CheckInReminderInput
	if err := requireIssuePartAlone(r, "check_in_reminder"); err != nil {
		return input, err
	}
	if string(raw) == "null" {
		return input, checkInInputError("check_in_reminder is null, and it names check_in_id and due_at")
	}
	if err := decodeIssuePart(raw, &input); err != nil {
		return input, err
	}
	switch {
	case input.CheckInID == "":
		return input, checkInInputError("check_in_reminder names no check_in_id, the id of the issue's check-in")
	case input.DueAt == nil:
		return input, checkInInputError("check_in_reminder names no due_at, the check-in's next_due_at as a read gave it")
	}
	return input, nil
}

func (s *Server) patchCheckInReminder(w http.ResponseWriter, r *http.Request, raw json.RawMessage) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if err := checkInReminderCallerRefusal(caller, human); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input, err := decodeCheckInReminder(r, raw)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	supplied := core.V2Body[PatchIssueV2Input](r).Actor
	session, noted, err := s.ResolveSessionOfAnyLength(r, caller, supplied)
	if err == nil {
		err = s.WriteAsSession(r, caller, noted, supplied)
	}
	var credential []byte
	if err == nil {
		credential, err = access.CredentialArgument(caller)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, issueKey := r.Context(), r.PathValue("key")
	tx, row, err := s.checkInReminderTx(ctx, issueKey, input.CheckInID, session, credential)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	now := s.CheckInClock().Now().Truncate(time.Microsecond)
	due := checkins.NextDue(row.AnchorAt, row.IntervalHours)
	if err := checkInReminderRefusal(row, session.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !input.DueAt.Equal(due) || now.Before(due) {
		recorded, found, err := recordedCheckInReminder(ctx, tx, row, *input.DueAt, session.ID)
		var checkIn json.RawMessage
		if err == nil && found {
			checkIn, err = s.IssueCheckInMember(ctx, tx, issueKey)
		}
		tx.Rollback(ctx)
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case found:
			s.answerCheckInWrite(w, r, issueKey, checkIn, &recorded)
		default:
			writeCheckInNotDue(w, r, row.ID, due, now)
		}
		return
	}
	var insertedAt string
	if err := tx.QueryRow(ctx, `select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`).Scan(&insertedAt); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the database clock for check-in %s: %w", row.ID, err))
		return
	}
	event, err := s.AppendEvent(ctx, tx, model.CheckInRemindedEvent.New(model.Event{}, session, model.CheckInRemindedPayload{
		Issue: row.IssueKey, CheckInID: row.ID, ThreadID: row.ThreadID, SessionID: row.SessionID,
		DueAt: due, RecordedAt: now, InsertedAt: insertedAt, Text: row.Prompt,
	}))
	if err == nil {
		_, err = tx.Exec(ctx, `update check_ins set anchor_at = $2, updated_at = $2 where id = $1`, row.ID, now)
	}
	var checkIn json.RawMessage
	if err == nil {
		checkIn, err = s.IssueCheckInMember(ctx, tx, issueKey)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("record a reminder of check-in %s: %w", row.ID, err))
		return
	}
	s.Publish(ctx, event)
	s.answerCheckInWrite(w, r, issueKey, checkIn, &CheckInReminderRecord{
		ID: strconv.FormatInt(event.ID, 10), DueAt: due, RecordedAt: now,
		Message: checkins.Message(checkins.MessageInput{IssueKey: row.IssueKey, ThreadID: row.ThreadID, Prompt: row.Prompt}),
	})
}

func checkInReminderRefusal(row checkins.Row, session string) error {
	switch {
	case row.SessionID != session:
		return checkInReminderOtherSession(row.ID)
	case row.State == model.CheckInStateRemoved:
		return core.Errorf(apicode.CheckInRemoved, "check-in %s is removed", row.ID)
	case !row.IssueOpen:
		return core.ErrIssueClosed
	case row.State == model.CheckInStatePaused:
		return core.Errorf(apicode.CheckInPaused, "check-in %s is paused", row.ID)
	}
	return nil
}

func writeCheckInNotDue(w http.ResponseWriter, r *http.Request, id string, due, now time.Time) {
	message := fmt.Sprintf("check-in %s is due at %s, and Dispatch's check-in clock reads %s: send the reminder again with this "+
		"due_at after due_at - now, at once where that is not positive, since a change of the interval or a resume can move "+
		"the due time into the past", id, due.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	core.WriteBody(w, r, apicode.CheckInNotDue, 0, func(name string) any {
		return CheckInNotDueBody{Code: name, Error: message, DueAt: due, Now: now}
	})
}

func recordedCheckInReminder(ctx context.Context, q core.Queryer, row checkins.Row, due time.Time, session string) (CheckInReminderRecord, bool, error) {
	var recorded CheckInReminderRecord
	var thread, text, recordedFor string
	err := q.QueryRow(ctx, `select e.id::text, (e.payload->>'due_at')::timestamptz, (e.payload->>'recorded_at')::timestamptz,
			e.payload->>'thread_id', e.payload->>'text', e.payload->>'session_id'
		from events e
		where e.type = 'check_in.reminded' and e.payload->>'check_in_id' = $1
		  and e.id > (select event_id_before_creation from check_ins where id = $1::uuid)
		order by (e.payload->>'inserted_at') collate "C" desc, e.id desc limit 1`, row.ID).
		Scan(&recorded.ID, &recorded.DueAt, &recorded.RecordedAt, &thread, &text, &recordedFor)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return CheckInReminderRecord{}, false, nil
	case err != nil:
		return CheckInReminderRecord{}, false, fmt.Errorf("read the newest reminder of check-in %s: %w", row.ID, err)
	case !recorded.DueAt.Equal(due) || recordedFor != session:
		return CheckInReminderRecord{}, false, nil
	}
	recorded.Message = checkins.Message(checkins.MessageInput{IssueKey: row.IssueKey, ThreadID: thread, Prompt: text})
	recorded.Repeated = true
	return recorded, true, nil
}

func (s *Server) checkInReminderTx(ctx context.Context, issueKey, id string, session model.Actor, credential []byte) (pgx.Tx, checkins.Row, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, checkins.Row{}, err
	}
	canonical, valid := canonicalCheckInReminderID(id)
	if !valid {
		return nil, checkins.Row{}, reminderTargetMissing(ctx, pool, issueKey, id, credential)
	}
	var found bool
	err = pool.QueryRow(ctx, `select true `+visibleCheckInReminder, canonical, credential, issueKey).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, checkins.Row{}, reminderTargetMissing(ctx, pool, issueKey, id, credential)
	}
	if err != nil {
		return nil, checkins.Row{}, fmt.Errorf("read the issue of check-in %s: %w", id, err)
	}
	core.MarkReadCheckPassed(ctx)
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.Deps.Events.LockOwners(ctx, tx, core.IssueOwner(issueKey).Event(session))
	})
	var row checkins.Row
	if err == nil {
		row, err = checkins.ScanRow(tx.QueryRow(ctx, `select `+checkins.RowColumns+` `+visibleCheckInReminder+` for update of ci`,
			canonical, credential, issueKey))
		if errors.Is(err, pgx.ErrNoRows) {
			err = reminderTargetMissing(ctx, tx, issueKey, id, credential)
		}
		if err != nil {
			tx.Rollback(ctx)
		}
	}
	return tx, row, err
}

func (s *Server) keptCheckInReminder(w http.ResponseWriter, r *http.Request, raw json.RawMessage, caller model.Actor, held core.HeldRequestKey) bool {
	var input CheckInReminderInput
	_ = json.Unmarshal(raw, &input)
	session, _, err := s.ResolveSessionOfAnyLength(r, caller, core.V2Body[PatchIssueV2Input](r).Actor)
	var credential []byte
	if err == nil {
		credential, err = access.CredentialArgument(caller)
	}
	if err == nil && !keptForSession(held, session.ID, caller) {
		err = core.Errorf(apicode.CheckInOtherSession, "the answer kept under this %s is another session's: record the reminder "+
			"under a key of your own", contracts.IdempotencyKeyHeader)
	}
	ctx, issueKey, pool := r.Context(), r.PathValue("key"), s.Deps.Store.Pool
	canonical, valid := canonicalCheckInReminderID(input.CheckInID)
	var row checkins.Row
	switch {
	case err != nil:
	case !valid:
		err = reminderTargetMissing(ctx, pool, issueKey, input.CheckInID, credential)
	default:
		row, err = checkins.ScanRow(pool.QueryRow(ctx, `select `+checkins.RowColumns+` `+visibleCheckInReminder, canonical, credential, issueKey))
		if errors.Is(err, pgx.ErrNoRows) {
			err = reminderTargetMissing(ctx, pool, issueKey, input.CheckInID, credential)
		} else if err == nil {
			err = checkInReminderRefusal(row, session.ID)
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func keptForSession(held core.HeldRequestKey, session string, caller model.Actor) bool {
	switch {
	case !held.Kept:
		return true
	case held.ChargedSession != "":
		return held.ChargedSession == accesslog.ClipID(session)
	}
	return held.Writer != "" && held.Writer == access.WriterMark(caller)
}
