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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	checkInThreadKindRefusal = apicode.Refusal{Condition: apicode.CheckInOnAnAskThread, Code: apicode.CheckInThreadKind}
	checkInOffAnIssueRefusal = apicode.Refusal{Condition: apicode.CheckInOffAnIssue, Code: apicode.CheckInThreadKind}
	checkInInputRefusal      = apicode.Refusal{Condition: apicode.CheckInRequestInvalid, Code: apicode.CheckInInput}
	checkInNotOwnerRefusal   = apicode.Refusal{Condition: apicode.CheckInOfAnotherPerson, Code: apicode.CheckInNotOwner}
	checkInExistsRefusal     = apicode.Refusal{Condition: apicode.CheckInAlreadyOnTheThread, Code: apicode.CheckInExists}
	checkInMissingRefusal    = apicode.Refusal{Condition: apicode.CheckInMissing, Code: apicode.CheckInNotFound}

	checkInIDUnknownRefusal    = apicode.Refusal{Condition: apicode.CheckInIDUnknown, Code: apicode.CheckInNotFound}
	checkInOtherSessionRefusal = apicode.Refusal{Condition: apicode.CheckInOfAnotherSession, Code: apicode.CheckInOtherSession}
	checkInRemovedRefusal      = apicode.Refusal{Condition: apicode.CheckInRemovedNow, Code: apicode.CheckInRemoved}
	checkInPausedRefusal       = apicode.Refusal{Condition: apicode.CheckInPausedNow, Code: apicode.CheckInPaused}
	checkInNotDueRefusal       = apicode.Refusal{Condition: apicode.CheckInEarly, Code: apicode.CheckInNotDue}
	checkInsOfAnotherSession   = apicode.Refusal{Condition: apicode.CheckInsNotTheSession, Code: apicode.SessionScope}
)

// maxCheckInReminders bounds the reminders a thread's check-in read answers.
const maxCheckInReminders = 200

type checkInInput struct {
	SessionID     *string `json:"session_id,omitempty" description:"The agent session that gets the issue's prompt. Required to turn a check-in on; the owner's change of it moves the check-in to another session."`
	State         *string `json:"state,omitempty" enum:"active,paused" description:"active or paused. A resume starts a new interval from now."`
	Prompt        *string `json:"prompt,omitempty" description:"The issue's prompt, 1 to 4000 characters. Taken only by a create on an issue that has no settings."`
	IntervalHours *int    `json:"interval_hours,omitempty" description:"The issue's interval: 1, 2, 4, 12 or 24. Taken only by a create on an issue that has no settings."`
}

type checkInSettingsInput struct {
	Prompt        string `json:"prompt" description:"The issue's prompt, 1 to 4000 characters."`
	IntervalHours int    `json:"interval_hours" description:"Hours between reminders: 1, 2, 4, 12 or 24."`
}

type checkInSettingsView struct {
	Prompt        string `json:"prompt"`
	IntervalHours int    `json:"interval_hours"`
}

type checkInView struct {
	ID            string            `json:"id"`
	IssueKey      string            `json:"issue_key"`
	ThreadID      string            `json:"thread_id" description:"The first comment of the thread."`
	Owner         string            `json:"owner" description:"The login of the person who turned the check-in on."`
	SessionID     string            `json:"session_id"`
	SessionTitle  string            `json:"session_title" description:"The newest title the session stamped; empty where it stamped none."`
	State         string            `json:"state" enum:"active,paused,removed"`
	IntervalHours int               `json:"interval_hours"`
	Prompt        string            `json:"prompt"`
	NextDueAt     *time.Time        `json:"next_due_at" description:"Null while the check-in is paused or removed, or its issue is closed."`
	Now           time.Time         `json:"now" description:"Dispatch's check-in clock at the read: wait next_due_at - now, not a time of your own clock."`
	Mark          model.CheckInMark `json:"mark"`
}

type checkInReminderView struct {
	ID           string    `json:"id"`
	SessionID    string    `json:"session_id"`
	SessionTitle string    `json:"session_title"`
	DueAt        time.Time `json:"due_at"`
	RecordedAt   time.Time `json:"recorded_at"`
	Text         string    `json:"text"`
}

type threadCheckInView struct {
	CheckIn   *checkInView          `json:"check_in"`
	Settings  *checkInSettingsView  `json:"settings"`
	Reminders []checkInReminderView `json:"reminders" nullable:"false"`
}

// sessionCheckInView is a check-in as its agent session reads it to know when its next reminder
// is due.
type sessionCheckInView struct {
	ID            string     `json:"id"`
	IssueKey      string     `json:"issue_key"`
	ThreadID      string     `json:"thread_id" description:"The first comment of the thread."`
	ThreadURL     string     `json:"thread_url" description:"dispatch://<issue_key>/comment/<thread_id>, the thread the session answers in."`
	State         string     `json:"state" enum:"active,paused"`
	IssueOpen     bool       `json:"issue_open"`
	IntervalHours int        `json:"interval_hours"`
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
	Text       string    `json:"text" description:"The issue's prompt at the record."`
	ThreadURL  string    `json:"thread_url"`
	IssueKey   string    `json:"issue_key"`
	ThreadID   string    `json:"thread_id"`
}

type recordedCheckInReminder struct {
	Reminder  checkInReminderRecord `json:"reminder"`
	NextDueAt time.Time             `json:"next_due_at"`
	Now       time.Time             `json:"now" description:"Dispatch's check-in clock at the record."`
}

// checkInNotDueBody is the refusal of an early reminder. due_at and now are members of the body
// itself, so the plugin waits due_at - now without reading the message.
type checkInNotDueBody struct {
	Code  string    `json:"code" enum:"CHECK_IN_NOT_DUE"`
	Error string    `json:"error"`
	DueAt time.Time `json:"due_at" description:"The due time the record is early for, by Dispatch's check-in clock."`
	Now   time.Time `json:"now" description:"Dispatch's check-in clock at the refusal: ask again after due_at - now, not by a time of your own clock."`
}

func checkInThreadURL(issueKey, thread string) string {
	return "dispatch://" + issueKey + "/comment/" + thread
}

type issueCheckInsView struct {
	Settings *checkInSettingsView `json:"settings"`
	CheckIns []checkInView        `json:"check_ins" nullable:"false"`
}

func checkInInputError(format string, args ...any) error {
	return core.Errorf(apicode.CheckInInput, format, args...)
}

func validCheckInPrompt(prompt string) error {
	if n := utf8.RuneCountInString(prompt); n < 1 || n > checkins.MaxPromptLength {
		return checkInInputError("prompt holds %d characters, and a prompt holds 1 to %d", n, checkins.MaxPromptLength)
	}
	return nil
}

func validCheckInInterval(hours int) error {
	if !checkins.ValidInterval(hours) {
		return checkInInputError("interval_hours is %d, and a check-in comes every 1, 2, 4, 12 or 24 hours", hours)
	}
	return nil
}

func (input checkInInput) validate() error {
	if input.SessionID != nil && !native.ValidNativeSessionID(*input.SessionID) {
		return checkInInputError("session_id %q is no session id that Envoy routes: 1 to %d bytes of letters, digits, -, /, _ and =",
			*input.SessionID, native.NativeSessionIDMaxBytes)
	}
	if input.State != nil && *input.State != model.CheckInStateActive && *input.State != model.CheckInStatePaused {
		return checkInInputError("state is %q, and a check-in is active or paused", *input.State)
	}
	if input.Prompt != nil {
		if err := validCheckInPrompt(*input.Prompt); err != nil {
			return err
		}
	}
	if input.IntervalHours != nil {
		return validCheckInInterval(*input.IntervalHours)
	}
	return nil
}

// requireKnownSession refuses a session_id that names no session Dispatch knows, so a typo does
// not start a check-in that nobody gets.
func (s *server) requireKnownSession(ctx context.Context, input checkInInput) error {
	if input.SessionID == nil {
		return nil
	}
	known, err := s.KnownSessions(ctx, []string{*input.SessionID})
	if err != nil {
		return err
	}
	if len(known) == 0 {
		return checkInInputError("session_id %q names no session Dispatch knows", *input.SessionID)
	}
	return nil
}

// checkInTx opens the write of a check-in on the thread of comment id under its issue's lock.
func (s *server) checkInTx(ctx context.Context, id string, actor model.Actor) (pgx.Tx, model.Comment, error) {
	var comment model.Comment
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if comment, err = s.LoadComment(ctx, tx, id); err != nil {
			return err
		}
		return s.Deps.Events.LockOwners(ctx, tx, core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event("", actor, nil))
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = missingCommentV2(id)
	}
	return tx, comment, err
}

// checkInThread is the first comment of the issue thread that holds comment, or the refusal of a
// thread that holds no check-in.
func checkInThread(ctx context.Context, q core.Queryer, comment model.Comment) (string, error) {
	if comment.IssueKey == nil {
		return "", core.Errorf(apicode.CheckInThreadKind, "comment %s is on a document, and a check-in belongs to a comment thread of an issue", comment.ID)
	}
	root, askID, err := threadRootOf(ctx, q, comment.ID)
	switch {
	case err != nil:
		return "", err
	case askID != "":
		return "", core.Errorf(apicode.CheckInThreadKind, "comment %s is in the thread of ask %s, and a check-in belongs to a comment thread", comment.ID, askID)
	case root == "":
		return "", core.Errorf(apicode.CheckInThreadKind, "comment %s's thread reaches no first comment", comment.ID)
	}
	return root, nil
}

func liveCheckInOf(ctx context.Context, tx pgx.Tx, thread string) (checkins.Row, bool, error) {
	var id string
	err := tx.QueryRow(ctx, `select id::text from check_ins where thread_id = $1 and state <> 'removed'`, thread).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return checkins.Row{}, false, nil
	}
	if err != nil {
		return checkins.Row{}, false, fmt.Errorf("read the check-in of thread %s: %w", thread, err)
	}
	row, err := checkins.LoadForUpdate(ctx, tx, id)
	return row, err == nil, err
}

func checkInChange(row checkins.Row, change, previous string) model.CheckInChangedPayload {
	return model.CheckInChangedPayload{
		CheckInID: row.ID, ThreadID: row.ThreadID, SessionID: row.SessionID, PreviousSessionID: previous, State: row.State, Change: change,
	}
}

func (s *server) appendCheckInChanges(ctx context.Context, tx pgx.Tx, actor model.Actor, issueKey string, changes ...model.CheckInChangedPayload) ([]model.Event, error) {
	written := make([]model.Event, 0, len(changes))
	for _, change := range changes {
		event, err := s.AppendEvent(ctx, tx, core.IssueOwner(issueKey).Event(model.CheckInChanged, actor, change))
		if err != nil {
			return nil, err
		}
		written = append(written, event)
	}
	return written, nil
}

func (s *server) putCheckIn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) || !s.requireReadCommentV2(w, r, id) {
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
	tx, comment, err := s.checkInTx(ctx, id, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	thread, err := checkInThread(ctx, tx, comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	row, found, err := liveCheckInOf(ctx, tx, thread)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	login, now := model.CanonicalLogin(actor.ID), s.CheckInClock().Now()
	var changes []model.CheckInChangedPayload
	status := http.StatusOK
	if !found {
		status = http.StatusCreated
		row, changes, err = createCheckIn(ctx, tx, *comment.IssueKey, thread, login, input, now)
	} else {
		changes, err = changeCheckIn(ctx, tx, &row, login, input, now)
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
	// The answer is read before the commit, so a write that committed never answers an error.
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

func createCheckIn(ctx context.Context, tx pgx.Tx, issueKey, thread, login string, input checkInInput, now time.Time) (checkins.Row, []model.CheckInChangedPayload, error) {
	if input.SessionID == nil {
		return checkins.Row{}, nil, checkInInputError("the thread has no check-in, and turning one on names session_id")
	}
	state := model.CheckInStateActive
	if input.State != nil {
		state = *input.State
	}
	prompt, hours := checkins.DefaultPrompt, checkins.DefaultIntervalHours
	if input.Prompt != nil {
		prompt = *input.Prompt
	}
	if input.IntervalHours != nil {
		hours = *input.IntervalHours
	}
	if _, err := tx.Exec(ctx, `insert into issue_check_in_settings (issue_key, prompt, interval_hours, updated_at, updated_by)
		values ($1, $2, $3, $4, $5) on conflict (issue_key) do nothing`, issueKey, prompt, hours, now, login); err != nil {
		return checkins.Row{}, nil, fmt.Errorf("seed the check-in settings of %s: %w", issueKey, err)
	}
	var id string
	err := tx.QueryRow(ctx, `insert into check_ins (issue_key, thread_id, owner_login, session_id, state, anchor_at, created_at, updated_at)
		values ($1, $2, $3, $4, $5, $6, $6, $6) returning id::text`, issueKey, thread, login, *input.SessionID, state, now).Scan(&id)
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return checkins.Row{}, nil, core.Errorf(apicode.CheckInExists, "the thread of comment %s has a check-in already", thread)
	}
	if err != nil {
		return checkins.Row{}, nil, fmt.Errorf("turn on a check-in on thread %s: %w", thread, err)
	}
	// The owner takes part in the thread with nothing unread, so its replies reach the owner's Inbox.
	if _, err := tx.Exec(ctx, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values (user_threads_login($1), $2, 'comment', (select project_key from issues where key = $3), $3, clock_timestamp())
		on conflict (login, thread_id) do nothing`, login, thread, issueKey); err != nil {
		return checkins.Row{}, nil, fmt.Errorf("record %s's place in thread %s: %w", login, thread, err)
	}
	row, err := checkins.LoadForUpdate(ctx, tx, id)
	if err != nil {
		return checkins.Row{}, nil, err
	}
	return row, []model.CheckInChangedPayload{checkInChange(row, model.CheckInChangeCreated, "")}, nil
}

// changeCheckIn applies the owner's change to the live check-in row. Another person's body that
// names a session reads as a create, which a thread that has a check-in refuses with 409.
func changeCheckIn(ctx context.Context, tx pgx.Tx, row *checkins.Row, login string, input checkInInput, now time.Time) ([]model.CheckInChangedPayload, error) {
	if row.OwnerLogin != login {
		if input.SessionID != nil {
			return nil, core.Errorf(apicode.CheckInExists, "the thread of comment %s has a check-in already, which %s owns", row.ThreadID, row.OwnerLogin)
		}
		return nil, core.Errorf(apicode.CheckInNotOwner, "only %s, who turned on this check-in, changes it", row.OwnerLogin)
	}
	switch {
	case input.Prompt != nil || input.IntervalHours != nil:
		return nil, checkInInputError("the thread has a check-in; PUT /api/v2/issues/%s/check-in-settings changes the issue's prompt and interval", row.IssueKey)
	case input.SessionID == nil && input.State == nil:
		return nil, checkInInputError("the body names neither session_id nor state")
	}
	var changes []model.CheckInChangedPayload
	if input.SessionID != nil && *input.SessionID != row.SessionID {
		previous := row.SessionID
		row.SessionID = *input.SessionID
		changes = append(changes, checkInChange(*row, model.CheckInChangeAgent, previous))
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
	if _, err := tx.Exec(ctx, `update check_ins set session_id = $2, state = $3, anchor_at = $4, updated_at = $5,
			session_since = case when session_id = $2 then session_since else clock_timestamp() end
		where id = $1`, row.ID, row.SessionID, row.State, row.AnchorAt, now); err != nil {
		return nil, fmt.Errorf("change check-in %s: %w", row.ID, err)
	}
	for index := range changes {
		changes[index].State = row.State
	}
	return changes, nil
}

func (s *server) deleteCheckIn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) || !s.requireReadCommentV2(w, r, id) {
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, comment, err := s.checkInTx(ctx, id, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	missing := core.Errorf(apicode.CheckInNotFound, "the thread of comment %s has no check-in", id)
	thread, err := checkInThread(ctx, tx, comment)
	if err != nil {
		var refused *apicode.Refused
		if errors.As(err, &refused) {
			err = missing
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	row, found, err := liveCheckInOf(ctx, tx, thread)
	switch {
	case err != nil:
	case !found:
		err = missing
	case row.OwnerLogin != model.CanonicalLogin(actor.ID):
		err = core.Errorf(apicode.CheckInNotOwner, "only %s, who turned on this check-in, removes it", row.OwnerLogin)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	now := s.CheckInClock().Now()
	if _, err := tx.Exec(ctx, `update check_ins set state = 'removed', updated_at = $2 where id = $1`, row.ID, now); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("remove check-in %s: %w", row.ID, err))
		return
	}
	row.State = model.CheckInStateRemoved
	s.finishCheckInWrite(w, r, tx, actor, row, http.StatusOK, []model.CheckInChangedPayload{checkInChange(row, model.CheckInChangeRemoved, "")})
}

func (s *server) putCheckInSettings(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireCallerReads(w, r, core.IssueNotFoundV2(key), core.ProjectPathIssueForAPI) {
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	input := core.V2Body[checkInSettingsInput](r)
	err := validCheckInPrompt(input.Prompt)
	if err == nil {
		err = validCheckInInterval(input.IntervalHours)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
			return core.IssueNotFoundOf(err, key)
		}
		return s.Deps.Events.LockOwners(ctx, tx, core.IssueOwner(key).Event("", actor, nil))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	login, now := model.CanonicalLogin(actor.ID), s.CheckInClock().Now()
	rows, err := tx.Query(ctx, `select `+checkins.RowColumns+` `+checkins.RowFrom+`
		where ci.issue_key = $1 and ci.state <> 'removed' order by ci.created_at, ci.id for update of ci`, key)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the check-ins of %s: %w", key, err))
		return
	}
	live, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkins.Row, error) { return checkins.ScanRow(row) })
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the check-ins of %s: %w", key, err))
		return
	}
	owns := false
	changes := make([]model.CheckInChangedPayload, 0, len(live))
	for _, row := range live {
		owns = owns || row.OwnerLogin == login
		changes = append(changes, checkInChange(row, model.CheckInChangeSettings, ""))
	}
	if !owns {
		s.WriteHandlerError(w, r, core.Errorf(apicode.CheckInNotOwner, "only a person who owns a check-in on %s changes its prompt and interval", key))
		return
	}
	if _, err := tx.Exec(ctx, `insert into issue_check_in_settings (issue_key, prompt, interval_hours, updated_at, updated_by)
		values ($1, $2, $3, $4, $5)
		on conflict (issue_key) do update set prompt = excluded.prompt, interval_hours = excluded.interval_hours,
			updated_at = excluded.updated_at, updated_by = excluded.updated_by`, key, input.Prompt, input.IntervalHours, now, login); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("write the check-in settings of %s: %w", key, err))
		return
	}
	events, err := s.appendCheckInChanges(ctx, tx, actor, key, changes...)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, events...)
	core.WriteJSON(w, http.StatusOK, checkInSettingsView{Prompt: input.Prompt, IntervalHours: input.IntervalHours})
}

func (s *server) getThreadCheckIn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) || !s.requireReadCommentV2(w, r, id) {
		return
	}
	answer := threadCheckInView{Reminders: []checkInReminderView{}}
	// One snapshot, so the check-in and its reminders agree with each other and with the settings.
	err := pgx.BeginTxFunc(r.Context(), s.Deps.Store.Pool, core.ReadOneSnapshot, func(tx pgx.Tx) error {
		ctx := r.Context()
		comment, err := s.LoadComment(ctx, tx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return missingCommentV2(id)
		}
		if err != nil || comment.IssueKey == nil {
			return err
		}
		if answer.Settings, err = checkInSettingsOf(ctx, tx, *comment.IssueKey); err != nil {
			return err
		}
		root, askID, err := threadRootOf(ctx, tx, id)
		if err != nil || askID != "" || root == "" {
			return err
		}
		views, err := s.checkInViews(ctx, tx, `ci.thread_id = $1 and ci.state <> 'removed'`, root)
		switch {
		case err != nil:
			return err
		case len(views) > 1:
			return fmt.Errorf("thread %s holds %d check-ins that are not removed, and check_ins_one_per_thread allows one", root, len(views))
		case len(views) == 1:
			answer.CheckIn = &views[0]
		}
		answer.Reminders, err = checkInReminders(ctx, tx, root)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) listIssueCheckIns(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	_, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	sight := access.VisibilityArgument(viewer)
	answer := issueCheckInsView{}
	err := pgx.BeginTxFunc(r.Context(), s.Deps.Store.Pool, core.ReadOneSnapshot, func(tx pgx.Tx) error {
		ctx := r.Context()
		var seen bool
		err := tx.QueryRow(ctx, `select `+inboxsql.ThreadVisible("i.project_key", "$2")+` from issues i where i.key = $1`, key, sight).Scan(&seen)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !seen {
			return core.IssueNotFoundV2(key)
		}
		if err != nil {
			return err
		}
		if answer.Settings, err = checkInSettingsOf(ctx, tx, key); err != nil {
			return err
		}
		answer.CheckIns, err = s.checkInViews(ctx, tx, `ci.issue_key = $1 and ci.state <> 'removed' and `+inboxsql.ThreadVisible("i.project_key", "$2"), key, sight)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func checkInSettingsOf(ctx context.Context, q core.Queryer, issueKey string) (*checkInSettingsView, error) {
	var settings checkInSettingsView
	err := q.QueryRow(ctx, `select prompt, interval_hours from issue_check_in_settings where issue_key = $1`, issueKey).Scan(&settings.Prompt, &settings.IntervalHours)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the check-in settings of %s: %w", issueKey, err)
	}
	return &settings, nil
}

// checkInRead is one check-in and, where the read asked for it, the time its silence counts from.
type checkInRead struct {
	row    checkins.Row
	silent *time.Time
}

// readCheckIns reads the check-ins where holds, oldest first. With silence, each carries the time
// its silence counts from; a read that shows no mark leaves that column out.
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

// checkInViews reads the check-ins where holds, oldest first, as Dispatch's check-in clock judges
// them now.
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

// checkInReminders reads the newest maxCheckInReminders reminders of the thread, oldest first, so a
// long-running check-in still shows its latest reminders.
func checkInReminders(ctx context.Context, q core.Queryer, thread string) ([]checkInReminderView, error) {
	rows, err := q.Query(ctx, `select r.id::text, r.session_id, r.due_at, r.recorded_at, r.text
		from check_in_reminders r join check_ins ci on ci.id = r.check_in_id
		where ci.thread_id = $1 order by r.inserted_at desc, r.id desc limit $2`, thread, maxCheckInReminders)
	if err != nil {
		return nil, fmt.Errorf("read the reminders of thread %s: %w", thread, err)
	}
	reminders, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkInReminderView, error) {
		var one checkInReminderView
		err := row.Scan(&one.ID, &one.SessionID, &one.DueAt, &one.RecordedAt, &one.Text)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the reminders of thread %s: %w", thread, err)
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
	// A session reads its own check-ins of every project: the prompt reaches it whatever its
	// credential can see. A credential that proves no session only names the one it acts as, so it
	// reads the check-ins of the issues it sees. It shows no mark, so it reads no silence.
	where, args := `ci.session_id = $1 and ci.state <> 'removed'`, []any{session.ID}
	if !core.CredentialProvesSession(caller) {
		viewer, err := s.ViewerAt(r.Context(), caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		where, args = where+` and `+inboxsql.ThreadVisible("i.project_key", "$2"), append(args, access.VisibilityArgument(viewer))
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
			ID: row.ID, IssueKey: row.IssueKey, ThreadID: row.ThreadID, ThreadURL: checkInThreadURL(row.IssueKey, row.ThreadID),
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
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	tx, row, err := s.checkInReminderTx(ctx, id, session, access.VisibilityArgument(viewer), core.CredentialProvesSession(caller))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// The clock is read under the row's lock, so a second record at one due time sees the first's
	// anchor and is early.
	now := s.CheckInClock().Now()
	due := checkins.NextDue(row.AnchorAt, row.IntervalHours)
	switch {
	case row.SessionID != session.ID:
		// The caller may see the check-in, but the session it names is not the caller's to learn.
		err = core.Errorf(apicode.CheckInOtherSession, "check-in %s names another session, and only that session records its reminders", row.ID)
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
		DueAt: due, RecordedAt: now, Text: row.Prompt, ThreadURL: checkInThreadURL(row.IssueKey, row.ThreadID), IssueKey: row.IssueKey, ThreadID: row.ThreadID,
	}
	// A reminder is a record of its issue that no issue owns, as a Legion run's records are: an event
	// the issue owned would move the issue's last_seq and update time, and so mark it unread for
	// every reader and show it as just changed.
	event, err := s.AppendEvent(ctx, tx, model.Event{Type: model.CheckInReminded, Actor: session, Payload: model.CheckInRemindedPayload{
		Issue: row.IssueKey, CheckInID: row.ID, ThreadID: row.ThreadID, SessionID: row.SessionID, DueAt: due, RecordedAt: now, Text: row.Prompt,
	}})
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

// checkInReminderTx opens the record of a reminder of check-in id under its issue's lock, with the
// check-in's row locked too. A check-in of an issue that sight, the caller's visibility argument,
// does not see is missing, before any other refusal, unless proven, the caller's credential proves
// its session, and the check-in names that session: a session records its own reminders of every
// project, as it lists them.
func (s *server) checkInReminderTx(ctx context.Context, id string, session model.Actor, sight []byte, proven bool) (pgx.Tx, checkins.Row, error) {
	missing := core.Errorf(apicode.CheckInNotFound, "no check-in has the id %s", id)
	if _, err := uuid.Parse(id); err != nil {
		return nil, checkins.Row{}, missing
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, checkins.Row{}, err
	}
	var issueKey string
	var seen bool
	err = pool.QueryRow(ctx, `select ci.issue_key, `+inboxsql.ThreadVisible("i.project_key", "$2")+`
		from check_ins ci join issues i on i.key = ci.issue_key where ci.id = $1`, id, sight).Scan(&issueKey, &seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, checkins.Row{}, missing
	}
	if err != nil {
		return nil, checkins.Row{}, fmt.Errorf("read the issue of check-in %s: %w", id, err)
	}
	var row checkins.Row
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if err := s.Deps.Events.LockOwners(ctx, tx, core.IssueOwner(issueKey).Event("", session, nil)); err != nil {
			return err
		}
		if row, err = checkins.LoadForUpdate(ctx, tx, id); err == nil && !seen && !(proven && row.SessionID == session.ID) {
			return missing
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = missing
	}
	return tx, row, err
}
