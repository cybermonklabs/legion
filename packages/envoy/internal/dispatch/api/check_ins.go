package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	SessionTitle  string            `json:"session_title" description:"The newest title the session stamped; empty where it stamped none."`
	State         string            `json:"state" enum:"active,paused,removed"`
	IntervalHours int               `json:"interval_hours" enum:"[1,2,4,12,24]"`
	Prompt        string            `json:"prompt"`
	NextDueAt     *time.Time        `json:"next_due_at" description:"Null while the check-in is paused or removed, or its issue is closed."`
	Now           time.Time         `json:"now" description:"Dispatch's check-in clock at the read: wait next_due_at - now, not a time of your own clock."`
	Mark          model.CheckInMark `json:"mark"`
}

type checkInReminderView struct {
	ID           string    `json:"id"`
	ThreadID     string    `json:"thread_id" description:"The first comment of the thread the reminder is in: its check-in's thread, which a move does not change."`
	SessionID    string    `json:"session_id"`
	SessionTitle string    `json:"session_title"`
	DueAt        time.Time `json:"due_at"`
	RecordedAt   time.Time `json:"recorded_at"`
	Text         string    `json:"text"`
}

type issueCheckInView struct {
	CheckIn   *checkInView          `json:"check_in" description:"The issue's check-in that is not removed; null where it has none."`
	Reminders []checkInReminderView `json:"reminders" nullable:"false"`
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
	ID         string    `json:"id"`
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

func (s *server) requireKnownSession(ctx context.Context, input checkInInput) error {
	if input.SessionID == nil {
		return nil
	}
	sessionID := *input.SessionID
	known, err := s.KnownSessions(ctx, []string{sessionID})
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
	return checkInInputError("session_id %q names no session Dispatch knows", sessionID)
}

func (s *server) checkInTx(r *http.Request, issueKey string, actor model.Actor) (pgx.Tx, error) {
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		return nil, err
	}
	return s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := s.Deps.Events.LockOwners(ctx, tx, core.IssueOwner(issueKey).Event("", actor, nil)); err != nil {
			return err
		}
		return requireVisibleIssue(ctx, tx, issueKey, credential)
	})
}

func requireVisibleIssue(ctx context.Context, q core.Queryer, issueKey string, credential []byte) error {
	var found int
	err := q.QueryRow(ctx, `select 1 from public.issues i where i.key = $1 and `+
		access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2")), issueKey, credential).Scan(&found)
	return core.IssueNotFoundOf(err, issueKey)
}

// missingCheckInIssue is the HidesRow of the check-in writes. It answers as the path's check
// answers an issue the caller may not read. It ignores its argument: HidesRow is passed the path's
// {id}, and these paths name {key}.
func missingCheckInIssue(string) error {
	code, message := core.SightNotFound(core.ProjectPathIssueForAPI, nil)
	return core.Errorf(code, "%s", message)
}

func (s *server) checkInThread(ctx context.Context, q core.Queryer, issueKey, commentID string) (string, error) {
	offTheIssue := core.Errorf(apicode.CheckInThreadKind, "thread_id %s names no comment of %s, and a check-in belongs to a comment thread of its issue", commentID, issueKey)
	canonical, valid := access.CanonicalID(commentID)
	if !valid {
		return "", offTheIssue
	}
	comment, err := s.LoadComment(ctx, q, canonical)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && (comment.IssueKey == nil || *comment.IssueKey != issueKey):
		return "", offTheIssue
	case err != nil:
		return "", err
	}
	root, askID, err := threadRootOf(ctx, q, canonical)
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

const removeCheckInSQL = `update check_ins set state = 'removed', updated_at = $2 where id = $1`

func liveCheckInOf(ctx context.Context, tx pgx.Tx, issueKey string) (checkins.Row, bool, error) {
	row, err := checkins.ScanRow(tx.QueryRow(ctx, `select `+checkins.RowColumns+` `+checkins.RowFrom+
		` where ci.issue_key = $1 and ci.state <> 'removed' for update of ci`, issueKey))
	if errors.Is(err, pgx.ErrNoRows) {
		return checkins.Row{}, false, nil
	}
	if err != nil {
		return checkins.Row{}, false, fmt.Errorf("read the check-in of %s: %w", issueKey, err)
	}
	return row, true, nil
}

func (s *server) removeDeletedThreadCheckIn(ctx context.Context, tx pgx.Tx, queue core.WriteQueue, comment model.Comment, actor model.Actor) (*model.Event, error) {
	if comment.IssueKey == nil {
		return nil, nil
	}
	row, found, err := liveCheckInOf(ctx, tx, *comment.IssueKey)
	if err != nil || !found || row.ThreadID != comment.ID {
		return nil, err
	}
	if err := core.QueueExec(queue, removeCheckInSQL, row.ID, s.CheckInClock().Now()); err != nil {
		return nil, err
	}
	row.State = model.CheckInStateRemoved
	return s.QueueEvent(queue, model.CheckInChangedEvent.New(core.IssueOwner(row.IssueKey).Event("", actor, nil), actor,
		checkInChange(row, model.CheckInChangeRemoved, "")))
}

func checkInChange(row checkins.Row, change, previous string) model.CheckInChangedPayload {
	return model.CheckInChangedPayload{
		CheckInID: row.ID, ThreadID: row.ThreadID, SessionID: row.SessionID, PreviousSessionID: previous, State: row.State, Change: change,
	}
}

func (s *server) appendCheckInChanges(ctx context.Context, tx pgx.Tx, actor model.Actor, issueKey string, changes ...model.CheckInChangedPayload) ([]model.Event, error) {
	written := make([]model.Event, 0, len(changes))
	for _, change := range changes {
		event, err := s.AppendEvent(ctx, tx, model.CheckInChangedEvent.New(core.IssueOwner(issueKey).Event("", actor, nil), actor, change))
		if err != nil {
			return nil, err
		}
		written = append(written, event)
	}
	return written, nil
}

func (s *server) putCheckIn(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireCallerReads(w, r, core.IssueNotFoundV2(key), core.ProjectPathIssueForAPI) {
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
		err = s.requireKnownSession(ctx, input)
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
	row, found, err := liveCheckInOf(ctx, tx, key)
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

func (s *server) finishCheckInWrite(w http.ResponseWriter, r *http.Request, tx pgx.Tx, actor model.Actor, row checkins.Row, status int, changes []model.CheckInChangedPayload) {
	ctx := r.Context()
	events, err := s.appendCheckInChanges(ctx, tx, actor, row.IssueKey, changes...)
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
	core.WriteJSON(w, status, views[0])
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
	return row, []model.CheckInChangedPayload{checkInChange(row, model.CheckInChangeCreated, "")}, nil
}

func moveCheckIn(ctx context.Context, tx pgx.Tx, old checkins.Row, thread string, input checkInInput, now time.Time) (checkins.Row, []model.CheckInChangedPayload, error) {
	if _, err := tx.Exec(ctx, removeCheckInSQL, old.ID, now); err != nil {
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
	change := checkInChange(row, model.CheckInChangeMoved, previous)
	change.PreviousThreadID = old.ThreadID
	return row, []model.CheckInChangedPayload{change}, nil
}

func insertCheckIn(ctx context.Context, tx pgx.Tx, row checkins.Row, now time.Time) (checkins.Row, error) {
	var id string
	if err := tx.QueryRow(ctx, `insert into check_ins (issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $8, $8) returning id::text`,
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
		changes = append(changes, checkInChange(*row, model.CheckInChangeAgent, previous))
	}
	if input.Prompt != nil && *input.Prompt != row.Prompt || input.IntervalHours != nil && *input.IntervalHours != row.IntervalHours {
		applyCheckInInput(row, checkInInput{Prompt: input.Prompt, IntervalHours: input.IntervalHours})
		changes = append(changes, checkInChange(*row, model.CheckInChangeSettings, ""))
	}
	if input.State != nil && *input.State != row.State {
		row.State = *input.State
		change := model.CheckInChangePaused
		if row.State == model.CheckInStateActive {
			change, row.AnchorAt = model.CheckInChangeResumed, now
		}
		changes = append(changes, checkInChange(*row, change, ""))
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

func (s *server) deleteCheckIn(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireCallerReads(w, r, core.IssueNotFoundV2(key), core.ProjectPathIssueForAPI) {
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
	row, found, err := liveCheckInOf(ctx, tx, key)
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
	if _, err := tx.Exec(ctx, removeCheckInSQL, row.ID, s.CheckInClock().Now()); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("remove check-in %s: %w", row.ID, err))
		return
	}
	row.State = model.CheckInStateRemoved
	s.finishCheckInWrite(w, r, tx, actor, row, http.StatusOK, []model.CheckInChangedPayload{checkInChange(row, model.CheckInChangeRemoved, "")})
}

func (s *server) getIssueCheckIn(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireCallerReads(w, r, core.IssueNotFoundV2(key), core.ProjectPathIssueForAPI) {
		return
	}
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := issueCheckInView{Reminders: []checkInReminderView{}}
	err = pgx.BeginTxFunc(r.Context(), s.Deps.Store.Pool, core.ReadOneSnapshot, func(tx pgx.Tx) error {
		ctx := r.Context()
		if err := requireVisibleIssue(ctx, tx, key, credential); err != nil {
			return err
		}
		views, err := s.checkInViews(ctx, tx, `ci.issue_key = $1 and ci.state <> 'removed'`, key)
		switch {
		case err != nil:
			return err
		case len(views) > 1:
			return fmt.Errorf("%s holds %d check-ins that are not removed, and check_ins_one_per_issue allows one", key, len(views))
		case len(views) == 1:
			answer.CheckIn = &views[0]
		}
		answer.Reminders, err = checkInReminders(ctx, tx, key)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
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

func (s *server) checkInViews(ctx context.Context, q core.Queryer, where string, args ...any) ([]checkInView, error) {
	found, err := readCheckIns(ctx, q, true, where, args...)
	if err != nil {
		return nil, err
	}
	sessions := make([]string, 0, len(found))
	for _, one := range found {
		sessions = append(sessions, one.row.SessionID)
	}
	titles, err := delivery.ResolveSessionTitles(ctx, q, sessions)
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
			SessionTitle: titles[row.SessionID], State: row.State, IntervalHours: row.IntervalHours, Prompt: row.Prompt,
			NextDueAt: next, Now: now, Mark: mark,
		})
	}
	return views, nil
}

func checkInReminders(ctx context.Context, q core.Queryer, issueKey string) ([]checkInReminderView, error) {
	rows, err := q.Query(ctx, `select r.id::text, ci.thread_id::text, r.session_id, r.due_at, r.recorded_at, r.text
		from check_in_reminders r join check_ins ci on ci.id = r.check_in_id
		where ci.issue_key = $1 order by r.inserted_at desc, r.id desc limit $2`, issueKey, maxCheckInReminders)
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
	titles, err := delivery.ResolveSessionTitles(ctx, q, sessions)
	if err != nil {
		return nil, err
	}
	for index := range reminders {
		reminders[index].SessionTitle = titles[reminders[index].SessionID]
	}
	return reminders, nil
}

func (s *server) listSessionCheckIns(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	session, err := s.BearerSessionActor(r, caller, &model.Actor{Kind: "session", ID: cmp.Or(core.RequestSession(r), r.PathValue("session_id"))})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	where, args := `ci.session_id = $1 and ci.state <> 'removed'`, []any{session.ID}
	if !core.CredentialProvesSession(caller) {
		credential, err := access.CredentialArgument(caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		where += ` and ` + access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2"))
		args = append(args, credential)
	}
	found, err := readCheckIns(r.Context(), pool, false, where, args...)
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
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) recordCheckInReminder(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	session, err := s.BearerSessionActor(r, caller, core.V2Body[core.ActorInput](r).Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	tx, row, err := s.checkInReminderTx(ctx, id, session, credential, checkInReminderSession(caller))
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
	reminder := checkInReminderRecord{
		DueAt: due, RecordedAt: now, Message: checkins.Message(checkins.MessageInput{IssueKey: row.IssueKey, ThreadID: row.ThreadID, Prompt: row.Prompt}),
	}
	event, err := s.AppendEvent(ctx, tx, model.CheckInRemindedEvent.New(model.Event{}, session, model.CheckInRemindedPayload{
		Issue: row.IssueKey, CheckInID: row.ID, ThreadID: row.ThreadID, SessionID: row.SessionID, DueAt: due, RecordedAt: now, Text: row.Prompt,
	}))
	if err == nil {
		err = tx.QueryRow(ctx, `insert into check_in_reminders (check_in_id, session_id, due_at, recorded_at, text, event_id)
			values ($1, $2, $3, $4, $5, $6) returning id::text`, row.ID, row.SessionID, due, now, row.Prompt, event.ID).Scan(&reminder.ID)
	}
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
	core.WriteJSON(w, http.StatusCreated, recordedCheckInReminder{Reminder: reminder, NextDueAt: checkins.NextDue(now, row.IntervalHours), Now: now})
}

func checkInReminderOtherSession(id string) error {
	return core.Errorf(apicode.CheckInOtherSession, "check-in %s names another session, and only that session records its reminders", id)
}

func checkInReminderMissing(id string) error {
	return core.Errorf(apicode.CheckInNotFound, "no check-in has the id %s", id)
}

var visibleCheckInReminder = checkins.RowFrom + ` where ci.id = $1 and
	(ci.session_id = $3 or ` + access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2")) + `)`

func checkInReminderSession(caller model.Actor) string {
	if core.CredentialProvesSession(caller) {
		return caller.ID
	}
	return ""
}

func (s *server) canReplayCheckInReminder(w http.ResponseWriter, r *http.Request) bool {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	session, _, err := s.ResolveBearerSession(r, caller, core.V2Body[core.ActorInput](r).Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	ctx, id := r.Context(), r.PathValue("id")
	canonical, valid := access.CanonicalID(id)
	if !valid {
		s.WriteHandlerError(w, r, checkInReminderMissing(id))
		return false
	}
	var assigned string
	err = s.Deps.Store.Pool.QueryRow(ctx, `select ci.session_id `+visibleCheckInReminder, canonical, credential, checkInReminderSession(caller)).Scan(&assigned)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		err = checkInReminderMissing(id)
	case err == nil && assigned != session.ID:
		err = checkInReminderOtherSession(id)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) checkInReminderTx(ctx context.Context, id string, session model.Actor, credential []byte, provenSession string) (pgx.Tx, checkins.Row, error) {
	missing := checkInReminderMissing(id)
	canonical, valid := access.CanonicalID(id)
	if !valid {
		return nil, checkins.Row{}, missing
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, checkins.Row{}, err
	}
	var issueKey string
	err = pool.QueryRow(ctx, `select ci.issue_key `+visibleCheckInReminder, canonical, credential, provenSession).Scan(&issueKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, checkins.Row{}, missing
	}
	if err != nil {
		return nil, checkins.Row{}, fmt.Errorf("read the issue of check-in %s: %w", id, err)
	}
	core.MarkReadCheckPassed(ctx)
	var row checkins.Row
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if err := s.Deps.Events.LockOwners(ctx, tx, core.IssueOwner(issueKey).Event("", session, nil)); err != nil {
			return err
		}
		row, err = checkins.ScanRow(tx.QueryRow(ctx, `select `+checkins.RowColumns+` `+visibleCheckInReminder+` for update of ci`,
			canonical, credential, provenSession))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = missing
	}
	return tx, row, err
}
