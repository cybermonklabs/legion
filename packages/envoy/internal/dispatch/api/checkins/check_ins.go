package checkins

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkins"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var (
	checkInThreadKindRefusal = apicode.Refusal{Condition: apicode.CheckInOnAnAskThread, Code: apicode.CheckInThreadKind}
	checkInOffAnIssueRefusal = apicode.Refusal{Condition: apicode.CheckInOffAnIssue, Code: apicode.CheckInThreadKind}
	checkInInputRefusal      = apicode.Refusal{Condition: apicode.CheckInRequestInvalid, Code: apicode.CheckInInput}
	checkInNotOwnerRefusal   = apicode.Refusal{Condition: apicode.CheckInOfAnotherPerson, Code: apicode.CheckInNotOwner}
	checkInMissingRefusal    = apicode.Refusal{Condition: apicode.CheckInMissing, Code: apicode.CheckInNotFound}

	checkInIDUnknownRefusal    = apicode.Refusal{Condition: apicode.CheckInIDUnknown, Code: apicode.CheckInNotFound}
	checkInOtherSessionRefusal = apicode.Refusal{Condition: apicode.CheckInOfAnotherSession, Code: apicode.CheckInOtherSession}
	checkInRemovedRefusal      = apicode.Refusal{Condition: apicode.CheckInRemovedNow, Code: apicode.CheckInRemoved}
	checkInPausedRefusal       = apicode.Refusal{Condition: apicode.CheckInPausedNow, Code: apicode.CheckInPaused}
	checkInNotDueRefusal       = apicode.Refusal{Condition: apicode.CheckInEarly, Code: apicode.CheckInNotDue}
	checkInsOfAnotherSession   = apicode.Refusal{Condition: apicode.CheckInsNotTheSession, Code: apicode.SessionScope}
)

const maxCheckInReminders = 200

type checkInInput struct {
	ThreadID      *string `json:"thread_id,omitempty" description:"A comment of the issue: the check-in takes the thread that holds it. Required to turn a check-in on; a comment of another thread moves the check-in there."`
	SessionID     *string `json:"session_id,omitempty" description:"The agent session that gets the prompt. Required to turn a check-in on; a change moves the check-in to another session."`
	Prompt        *string `json:"prompt,omitempty" minLength:"1" maxLength:"4000" description:"The prompt, 1 to 4000 characters. A check-in turned on without one takes the default prompt."`
	IntervalHours *int    `json:"interval_hours,omitempty" enum:"[1,2,4,12,24]" description:"Hours between reminders: 1, 2, 4, 12 or 24. A check-in turned on without one comes every 2 hours."`
	State         *string `json:"state,omitempty" enum:"active,paused" description:"active or paused. A resume starts a new interval from now."`
}

type checkInView struct {
	ID            string            `json:"id"`
	IssueKey      string            `json:"issue_key"`
	ThreadID      string            `json:"thread_id" description:"The first comment of the thread."`
	Owner         string            `json:"owner" description:"The login of the person who turned the check-in on."`
	SessionID     string            `json:"session_id"`
	State         string            `json:"state" enum:"active,paused,removed"`
	IntervalHours int               `json:"interval_hours" enum:"[1,2,4,12,24]"`
	Prompt        string            `json:"prompt"`
	NextDueAt     *time.Time        `json:"next_due_at" description:"Null while the check-in is paused or removed, or its issue is closed."`
	Now           time.Time         `json:"now" description:"Dispatch's check-in clock at the read: wait next_due_at - now, not a time of your own clock."`
	Mark          model.CheckInMark `json:"mark"`
}

type titledCheckInView struct {
	checkInView
	SessionTitle string `json:"session_title" description:"The newest title the session stamped; empty where it stamped none and where the reader may not see the session."`
}

type checkInReminderView struct {
	ID           string    `json:"id" description:"The ID of the check_in.reminded event as decimal text."`
	ThreadID     string    `json:"thread_id" description:"The first comment of the thread the reminder is in: its check-in's thread, which a move does not change."`
	SessionID    string    `json:"session_id"`
	SessionTitle string    `json:"session_title"`
	DueAt        time.Time `json:"due_at"`
	RecordedAt   time.Time `json:"recorded_at"`
	Text         string    `json:"text"`
}

type issueCheckInView struct {
	CheckIn *titledCheckInView `json:"check_in" description:"The issue's check-in that is not removed; null where it has none."`
}

type issueCheckInRemindersView struct {
	Reminders []checkInReminderView `json:"reminders" nullable:"false"`
}

type recordCheckInReminderInput struct {
	CheckInID string       `json:"check_in_id" description:"The ID of the check-in that is due on the issue."`
	Actor     *model.Actor `json:"actor,omitempty"`
}

type sessionCheckInView struct {
	ID            string     `json:"id"`
	IssueKey      string     `json:"issue_key"`
	ThreadID      string     `json:"thread_id" description:"The first comment of the thread."`
	ThreadURL     string     `json:"thread_url" description:"dispatch://<issue_key>/comment/<thread_id>, the thread the session answers in."`
	State         string     `json:"state" enum:"active,paused"`
	IssueOpen     bool       `json:"issue_open"`
	IntervalHours int        `json:"interval_hours" enum:"[1,2,4,12,24]"`
	Prompt        string     `json:"prompt"`
	NextDueAt     *time.Time `json:"next_due_at" description:"Null while the check-in is paused or its issue is closed."`
}

type sessionCheckInsView struct {
	Now      time.Time            `json:"now" description:"Dispatch's check-in clock at the read: wait next_due_at - now, not a time of your own clock."`
	CheckIns []sessionCheckInView `json:"check_ins" nullable:"false"`
}

type checkInReminderRecord struct {
	ID         string    `json:"id" description:"The ID of the check_in.reminded event as decimal text."`
	DueAt      time.Time `json:"due_at" description:"The due time the reminder answers: one interval after the start of the interval it ends."`
	RecordedAt time.Time `json:"recorded_at" description:"Dispatch's check-in clock at the record; the next interval starts here."`
	Message    string    `json:"message" description:"The whole text for the agent session, which Dispatch composes: the thread's address, the command that answers in it, and the check-in's prompt. Give it to the agent unchanged."`
}

type recordedCheckInReminder struct {
	Reminder  checkInReminderRecord `json:"reminder"`
	NextDueAt time.Time             `json:"next_due_at"`
	Now       time.Time             `json:"now" description:"Dispatch's check-in clock at the record."`
}

type checkInNotDueBody struct {
	Code  string    `json:"code" enum:"CHECK_IN_NOT_DUE"`
	Error string    `json:"error"`
	DueAt time.Time `json:"due_at" description:"The due time the record is early for, by Dispatch's check-in clock."`
	Now   time.Time `json:"now" description:"Dispatch's check-in clock at the refusal: ask again after due_at - now, not by a time of your own clock."`
}

func checkInInputError(format string, args ...any) error {
	return core.Errorf(apicode.CheckInInput, format, args...)
}

func (input checkInInput) validate() error {
	if input.ThreadID == nil && input.SessionID == nil && input.Prompt == nil && input.IntervalHours == nil && input.State == nil {
		return checkInInputError("the body names none of thread_id, session_id, prompt, interval_hours and state")
	}
	if input.SessionID != nil && !native.ValidNativeSessionID(*input.SessionID) {
		return checkInInputError("session_id %q is no session id that Envoy routes: 1 to %d bytes of letters, digits, -, /, _ and =",
			*input.SessionID, native.NativeSessionIDMaxBytes)
	}
	if input.State != nil && *input.State != model.CheckInStateActive && *input.State != model.CheckInStatePaused {
		return checkInInputError("state is %q, and a check-in is active or paused", *input.State)
	}
	if input.Prompt != nil {
		if n := utf8.RuneCountInString(*input.Prompt); n < 1 || n > checkins.MaxPromptLength {
			return checkInInputError("prompt holds %d characters, and a prompt holds 1 to %d", n, checkins.MaxPromptLength)
		}
	}
	if input.IntervalHours != nil && !checkins.ValidInterval(*input.IntervalHours) {
		return checkInInputError("interval_hours is %d, and a check-in comes every 1, 2, 4, 12 or 24 hours", *input.IntervalHours)
	}
	return nil
}

func (s *Server) requireKnownSession(ctx context.Context, w http.ResponseWriter, input checkInInput) error {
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
		roster := s.ListRouteRoster(ctx)
		for _, session := range roster.Sessions {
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
		return requireVisibleIssue(ctx, tx, issueKey, credential)
	})
}

func requireVisibleIssue(ctx context.Context, q core.Queryer, issueKey string, credential []byte) error {
	return core.IssueNotFoundOf(findVisibleIssue(ctx, q, issueKey, credential), issueKey)
}

func findVisibleIssue(ctx context.Context, q core.Queryer, issueKey string, credential []byte) error {
	defer core.AuthTimeOf(ctx).Span()()
	var found int
	return q.QueryRow(ctx, `select 1 from public.issues i where i.key = $1 and `+
		access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2")), issueKey, credential).Scan(&found)
}

// missingCheckInIssue is the HidesRow of the check-in writes. It answers as the path's check
// answers an issue the caller may not read. It ignores its argument: HidesRow is passed the path's
// {id}, and these paths name {key}.
func missingCheckInIssue(string) error {
	code, message := apiaccess.SightNotFound(routing.ProjectPathIssue, nil)
	return core.Errorf(code, "%s", message)
}

func (s *Server) checkInThread(ctx context.Context, q core.Queryer, issueKey, commentID string) (string, error) {
	offTheIssue := core.Errorf(apicode.CheckInThreadKind, "thread_id %s names no comment of %s, and a check-in belongs to a comment thread of its issue", commentID, issueKey)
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
	root, askID, err := conversations.ThreadRootOf(ctx, q, canonical)
	switch {
	case err != nil:
		return "", err
	case askID != "":
		return "", core.Errorf(apicode.CheckInThreadKind, "comment %s is in the thread of ask %s, and a check-in belongs to a comment thread", commentID, askID)
	case root == "":
		return "", core.Errorf(apicode.CheckInThreadKind, "comment %s's thread reaches no first comment", commentID)
	}
	var deleted bool
	if err := q.QueryRow(ctx, `select deleted_at is not null from comments where id = $1`, root).Scan(&deleted); err != nil {
		return "", fmt.Errorf("read the first comment %s of comment %s's thread: %w", root, commentID, err)
	}
	if deleted {
		return "", core.Errorf(apicode.CheckInThreadKind, "the first comment %s of comment %s's thread is deleted, so no answer can be posted in that thread", root, commentID)
	}
	return root, nil
}

func (s *Server) putCheckIn(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireCallerReads(w, r, core.IssueNotFoundV2(key), routing.ProjectPathIssue) {
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	input := core.V2Body[checkInInput](r)
	ctx := r.Context()
	err := input.validate()
	if err == nil {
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
	login, now := model.CanonicalLogin(actor.ID), s.CheckInClock().Now()
	row, found, err := core.LiveCheckInOf(ctx, tx, key)
	if err == nil && found && row.OwnerLogin != login {
		err = core.Errorf(apicode.CheckInNotOwner, "only %s, who turned on the check-in of %s, changes it", row.OwnerLogin, key)
	}
	thread := ""
	if err == nil && input.ThreadID != nil {
		thread, err = s.checkInThread(ctx, tx, key, *input.ThreadID)
	}
	var changes []model.CheckInChangedPayload
	status := http.StatusCreated
	switch {
	case err != nil:
	case !found:
		row, changes, err = startCheckIn(ctx, tx, key, thread, login, input, now)
	case thread != "" && thread != row.ThreadID:
		row, changes, err = moveCheckIn(ctx, tx, row, thread, input, now)
	default:
		status = http.StatusOK
		changes, err = changeCheckIn(ctx, tx, &row, input, now)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.finishCheckInWrite(w, r, tx, actor, row, status, changes)
}

func (s *Server) finishCheckInWrite(w http.ResponseWriter, r *http.Request, tx pgx.Tx, actor model.Actor, row checkins.Row, status int, changes []model.CheckInChangedPayload) {
	ctx := r.Context()
	events, err := s.AppendCheckInChanges(ctx, tx, actor, row.IssueKey, changes...)
	var views []checkInView
	if err == nil {
		views, err = s.checkInViews(ctx, tx, `ci.id = $1`, row.ID)
	}
	if err == nil && len(views) != 1 {
		err = fmt.Errorf("read check-in %s after its write: found %d", row.ID, len(views))
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, events...)
	routing.WriteJSON(w, status, views[0])
}

func applyCheckInInput(row *checkins.Row, input checkInInput) {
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

func startCheckIn(ctx context.Context, tx pgx.Tx, issueKey, thread, login string, input checkInInput, now time.Time) (checkins.Row, []model.CheckInChangedPayload, error) {
	if thread == "" || input.SessionID == nil {
		return checkins.Row{}, nil, checkInInputError("%s has no check-in, and turning one on names thread_id and session_id", issueKey)
	}
	row := checkins.Row{
		IssueKey: issueKey, ThreadID: thread, OwnerLogin: login, State: model.CheckInStateActive,
		Prompt: checkins.DefaultPrompt, IntervalHours: checkins.DefaultIntervalHours,
	}
	applyCheckInInput(&row, input)
	row, err := insertCheckIn(ctx, tx, row, now)
	if err != nil {
		return checkins.Row{}, nil, err
	}
	return row, []model.CheckInChangedPayload{core.CheckInChange(row, model.CheckInChangeCreated, "")}, nil
}

func moveCheckIn(ctx context.Context, tx pgx.Tx, old checkins.Row, thread string, input checkInInput, now time.Time) (checkins.Row, []model.CheckInChangedPayload, error) {
	if _, err := tx.Exec(ctx, core.RemoveCheckInSQL, old.ID, now); err != nil {
		return checkins.Row{}, nil, fmt.Errorf("end check-in %s in thread %s: %w", old.ID, old.ThreadID, err)
	}
	next := old
	next.ThreadID = thread
	applyCheckInInput(&next, input)
	row, err := insertCheckIn(ctx, tx, next, now)
	if err != nil {
		return checkins.Row{}, nil, err
	}
	previous := ""
	if row.SessionID != old.SessionID {
		previous = old.SessionID
	}
	change := core.CheckInChange(row, model.CheckInChangeMoved, previous)
	change.PreviousThreadID = old.ThreadID
	return row, []model.CheckInChangedPayload{change}, nil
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

func changeCheckIn(ctx context.Context, tx pgx.Tx, row *checkins.Row, input checkInInput, now time.Time) ([]model.CheckInChangedPayload, error) {
	var changes []model.CheckInChangedPayload
	if input.SessionID != nil && *input.SessionID != row.SessionID {
		previous := row.SessionID
		row.SessionID = *input.SessionID
		changes = append(changes, core.CheckInChange(*row, model.CheckInChangeAgent, previous))
	}
	if input.Prompt != nil && *input.Prompt != row.Prompt || input.IntervalHours != nil && *input.IntervalHours != row.IntervalHours {
		applyCheckInInput(row, checkInInput{Prompt: input.Prompt, IntervalHours: input.IntervalHours})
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

func (s *Server) deleteCheckIn(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireCallerReads(w, r, core.IssueNotFoundV2(key), routing.ProjectPathIssue) {
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.checkInTx(r, key, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	row, found, err := core.LiveCheckInOf(ctx, tx, key)
	switch {
	case err != nil:
	case !found:
		err = core.Errorf(apicode.CheckInNotFound, "%s has no check-in", key)
	case row.OwnerLogin != model.CanonicalLogin(actor.ID):
		err = core.Errorf(apicode.CheckInNotOwner, "only %s, who turned on the check-in of %s, removes it", row.OwnerLogin, key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, core.RemoveCheckInSQL, row.ID, s.CheckInClock().Now()); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("remove check-in %s: %w", row.ID, err))
		return
	}
	row.State = model.CheckInStateRemoved
	s.finishCheckInWrite(w, r, tx, actor, row, http.StatusOK, []model.CheckInChangedPayload{core.CheckInChange(row, model.CheckInChangeRemoved, "")})
}

func (s *Server) getIssueCheckIn(w http.ResponseWriter, r *http.Request) {
	var answer issueCheckInView
	if s.readIssueCheckInSnapshot(w, r, func(ctx context.Context, tx pgx.Tx, key string) error {
		views, err := s.checkInViews(ctx, tx, `ci.issue_key = $1 and ci.state <> 'removed'`, key)
		switch {
		case err != nil:
			return err
		case len(views) > 1:
			return fmt.Errorf("%s holds %d check-ins that are not removed, and check_ins_one_per_issue allows one", key, len(views))
		case len(views) == 1:
			titles, err := s.SeenSessionTitles(ctx, tx, []string{views[0].SessionID})
			if err != nil {
				return err
			}
			answer.CheckIn = &titledCheckInView{checkInView: views[0], SessionTitle: titles[views[0].SessionID]}
		}
		return nil
	}) {
		routing.WriteJSON(w, http.StatusOK, answer)
	}
}

func (s *Server) getIssueCheckInReminders(w http.ResponseWriter, r *http.Request) {
	var answer issueCheckInRemindersView
	if s.readIssueCheckInSnapshot(w, r, func(ctx context.Context, tx pgx.Tx, key string) error {
		var err error
		answer.Reminders, err = s.checkInReminders(ctx, tx, key)
		return err
	}) {
		routing.WriteJSON(w, http.StatusOK, answer)
	}
}

func (s *Server) readIssueCheckInSnapshot(w http.ResponseWriter, r *http.Request, read func(context.Context, pgx.Tx, string) error) bool {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return false
	}
	credential, err := core.CredentialArgumentIn(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	err = legionkit.Of(s.Server).InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		if err := requireVisibleIssue(ctx, tx, key, credential); err != nil {
			return err
		}
		return read(ctx, tx, key)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

type checkInRead struct {
	row    checkins.Row
	silent *time.Time
}

func readCheckIns(ctx context.Context, q core.Queryer, silence bool, where string, args ...any) ([]checkInRead, error) {
	columns := checkins.RowColumns
	if silence {
		columns += ", " + checkins.SilentSinceSQL
	}
	rows, err := q.Query(ctx, `select `+columns+` `+checkins.RowFrom+` where `+where+` order by ci.created_at, ci.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read check-ins: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkInRead, error) {
		var one checkInRead
		var extra []any
		if silence {
			extra = append(extra, &one.silent)
		}
		var err error
		one.row, err = checkins.ScanRow(row, extra...)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("read check-ins: %w", err)
	}
	return found, nil
}

func (s *Server) checkInViews(ctx context.Context, q core.Queryer, where string, args ...any) ([]checkInView, error) {
	found, err := readCheckIns(ctx, q, true, where, args...)
	if err != nil {
		return nil, err
	}
	now := s.CheckInClock().Now()
	views := make([]checkInView, 0, len(found))
	for _, one := range found {
		row := one.row
		mark, next := checkins.Judge(row, one.silent, now)
		views = append(views, checkInView{
			ID: row.ID, IssueKey: row.IssueKey, ThreadID: row.ThreadID, Owner: row.OwnerLogin, SessionID: row.SessionID,
			State: row.State, IntervalHours: row.IntervalHours, Prompt: row.Prompt,
			NextDueAt: next, Now: now, Mark: mark,
		})
	}
	return views, nil
}

func (s *Server) checkInReminders(ctx context.Context, q core.Queryer, issueKey string) ([]checkInReminderView, error) {
	rows, err := q.Query(ctx, `select r.id::text, ci.thread_id::text, r.payload->>'session_id',
		(r.payload->>'due_at')::timestamptz, (r.payload->>'recorded_at')::timestamptz, r.payload->>'text'
		from check_ins ci cross join lateral (
			select id, payload, (payload->>'inserted_at') collate "C" as inserted_at from events
			where type = 'check_in.reminded' and payload->>'check_in_id' = ci.id::text
			  and id > ci.event_id_before_creation
			order by inserted_at desc, id desc limit $2
		) r where ci.issue_key = $1 order by r.inserted_at desc, r.id desc limit $2`, issueKey, maxCheckInReminders)
	if err != nil {
		return nil, fmt.Errorf("read the reminders of %s: %w", issueKey, err)
	}
	reminders, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkInReminderView, error) {
		var one checkInReminderView
		err := row.Scan(&one.ID, &one.ThreadID, &one.SessionID, &one.DueAt, &one.RecordedAt, &one.Text)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the reminders of %s: %w", issueKey, err)
	}
	slices.Reverse(reminders)
	sessions := make([]string, 0, len(reminders))
	for _, one := range reminders {
		sessions = append(sessions, one.SessionID)
	}
	titles, err := s.SeenSessionTitles(ctx, q, sessions)
	if err != nil {
		return nil, err
	}
	for index := range reminders {
		reminders[index].SessionTitle = titles[reminders[index].SessionID]
	}
	return reminders, nil
}

func (s *Server) listSessionCheckIns(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	named := &model.Actor{Kind: "session", ID: cmp.Or(core.RequestSession(r), r.PathValue("session_id"))}
	if named.ID == r.PathValue("session_id") {
		_, hidden, err := s.NamedSessionViewer(r.Context(), caller, named.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if hidden {
			routing.WriteJSON(w, http.StatusOK, sessionCheckInsView{Now: s.CheckInClock().Now(), CheckIns: []sessionCheckInView{}})
			return
		}
	}
	session, err := s.BearerSessionActor(r, caller, named)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	where := `ci.session_id = $1 and ci.state <> 'removed' and ` + access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2"))
	found, err := readCheckIns(r.Context(), pool, false, where, session.ID, credential)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	now := s.CheckInClock().Now()
	answer := sessionCheckInsView{Now: now, CheckIns: make([]sessionCheckInView, 0, len(found))}
	for _, one := range found {
		row := one.row
		_, next := checkins.Judge(row, nil, now)
		answer.CheckIns = append(answer.CheckIns, sessionCheckInView{
			ID: row.ID, IssueKey: row.IssueKey, ThreadID: row.ThreadID, ThreadURL: checkins.ThreadURL(row.IssueKey, row.ThreadID),
			State: row.State, IssueOpen: row.IssueOpen, IntervalHours: row.IntervalHours, Prompt: row.Prompt, NextDueAt: next,
		})
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) recordCheckInReminder(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	input := core.V2Body[recordCheckInReminderInput](r)
	supplied := input.Actor
	session, noted, err := s.ResolveSessionOfAnyLength(r, caller, supplied)
	if err == nil {
		err = s.WriteAsSession(r, caller, noted, supplied)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := access.CredentialArgument(caller)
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
	if row.SessionID != session.ID {
		s.WriteHandlerError(w, r, checkInReminderOtherSession(row.ID))
		return
	}
	now := s.CheckInClock().Now().Truncate(time.Microsecond)
	due := checkins.NextDue(row.AnchorAt, row.IntervalHours)
	switch {
	case row.State == model.CheckInStateRemoved:
		err = core.Errorf(apicode.CheckInRemoved, "check-in %s is removed", row.ID)
	case !row.IssueOpen:
		err = core.ErrIssueClosed
	case row.State == model.CheckInStatePaused:
		err = core.Errorf(apicode.CheckInPaused, "check-in %s is paused", row.ID)
	case now.Before(due):
		message := fmt.Sprintf("check-in %s is due at %s, and Dispatch's check-in clock reads %s", row.ID, due.Format(time.RFC3339), now.Format(time.RFC3339))
		core.WriteBody(w, r, apicode.CheckInNotDue, 0, func(name string) any {
			return checkInNotDueBody{Code: name, Error: message, DueAt: due, Now: now}
		})
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("record a reminder of check-in %s: %w", row.ID, err))
		return
	}
	s.Publish(ctx, event)
	reminder := checkInReminderRecord{
		ID: strconv.FormatInt(event.ID, 10), DueAt: due, RecordedAt: now,
		Message: checkins.Message(checkins.MessageInput{IssueKey: row.IssueKey, ThreadID: row.ThreadID, Prompt: row.Prompt}),
	}
	routing.WriteJSON(w, http.StatusCreated, recordedCheckInReminder{Reminder: reminder, NextDueAt: checkins.NextDue(now, row.IntervalHours), Now: now})
}

func checkInReminderOtherSession(id string) error {
	return core.Errorf(apicode.CheckInOtherSession, "check-in %s names another session, and only that session records its reminders", id)
}

func checkInReminderMissing(id string) error {
	return core.Errorf(apicode.CheckInNotFound, "no check-in has the id %s", id)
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
		return missingCheckInIssue(issueKey)
	case err != nil:
		return err
	default:
		core.MarkReadCheckPassed(ctx)
		return checkInReminderMissing(id)
	}
}

var visibleCheckInReminder = checkins.RowFrom + ` where ci.issue_key = $3 and ci.id = $1 and ` +
	access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2"))

func (s *Server) canReplayCheckInReminder(w http.ResponseWriter, r *http.Request) bool {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	input := core.V2Body[recordCheckInReminderInput](r)
	session, _, err := s.ResolveSessionOfAnyLength(r, caller, input.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	ctx, issueKey, id := r.Context(), r.PathValue("key"), input.CheckInID
	canonical, valid := canonicalCheckInReminderID(id)
	if !valid {
		s.WriteHandlerError(w, r, reminderTargetMissing(ctx, s.Deps.Store.Pool, issueKey, id, credential))
		return false
	}
	var assigned string
	err = s.Deps.Store.Pool.QueryRow(ctx, `select ci.session_id `+visibleCheckInReminder,
		canonical, credential, issueKey).Scan(&assigned)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		err = reminderTargetMissing(ctx, s.Deps.Store.Pool, issueKey, id, credential)
	case err == nil && assigned != session.ID:
		err = checkInReminderOtherSession(id)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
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
