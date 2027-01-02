package checkins

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	checkInIDUnknownRefusal    = apicode.Refusal{Condition: apicode.CheckInIDUnknown, Code: apicode.CheckInNotFound}
	checkInOtherSessionRefusal = apicode.Refusal{Condition: apicode.CheckInOfAnotherSession, Code: apicode.CheckInOtherSession}
	checkInRemovedRefusal      = apicode.Refusal{Condition: apicode.CheckInRemovedNow, Code: apicode.CheckInRemoved}
	checkInPausedRefusal       = apicode.Refusal{Condition: apicode.CheckInPausedNow, Code: apicode.CheckInPaused}
	checkInNotDueRefusal       = apicode.Refusal{Condition: apicode.CheckInEarly, Code: apicode.CheckInNotDue}
	checkInsOfAnotherSession   = apicode.Refusal{Condition: apicode.CheckInsNotTheSession, Code: apicode.SessionScope}
)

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
	IntervalHours int        `json:"interval_hours" enum:"1,2,4,12,24"`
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

func findVisibleIssue(ctx context.Context, q core.Queryer, issueKey string, credential []byte) error {
	defer core.AuthTimeOf(ctx).Span()()
	var found int
	return q.QueryRow(ctx, `select 1 from public.issues i where i.key = $1 and `+
		access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2")), issueKey, credential).Scan(&found)
}

func missingCheckInIssue() error {
	code, message := apiaccess.SightNotFound(routing.ProjectPathIssue, nil)
	return core.Errorf(code, "%s", message)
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
	tasks, err := s.reminderTasks(r, issueKey, input.CheckInID, credential)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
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
	person, err := personName(ctx, tx, row.OwnerLogin)
	var questions []checkins.Question
	if err == nil {
		questions, err = checkins.OpenQuestions(ctx, tx, row.ID)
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
	answer := recordedCheckInReminder{
		Reminder: checkInReminderRecord{
			ID: strconv.FormatInt(event.ID, 10), DueAt: due, RecordedAt: now,
			Message: checkins.Message(checkins.MessageInput{
				IssueKey: row.IssueKey, ThreadID: row.ThreadID, Person: person, DueAt: due, Prompt: row.Prompt, Tasks: tasks, Questions: questions,
			}),
		},
		NextDueAt: checkins.NextDue(now, row.IntervalHours), Now: now,
	}
	if err == nil {
		err = core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusCreated, Body: answer, Events: []model.Event{event}})
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("record a reminder of check-in %s: %w", row.ID, err))
		return
	}
	s.Publish(ctx, event)
	routing.WriteJSON(w, http.StatusCreated, answer)
}

// reminderTasks reads the tasks under way that the form of a reminder gives a line, as the report
// form reads them, before the reminder's transaction, which holds the one connection that a request
// may. Where the caller does not see the check-in, it reads none and leaves the refusal to that
// transaction.
func (s *Server) reminderTasks(r *http.Request, issueKey, id string, credential []byte) ([]checkins.MessageTask, error) {
	canonical, valid := canonicalCheckInReminderID(id)
	if !valid {
		return nil, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	switch err := visibleReminderCheckIn(r.Context(), pool, canonical, credential, issueKey); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the check-in %s of %s: %w", id, issueKey, err)
	}
	read, _, err := s.reportTasks(r, issueKey)
	if err != nil {
		return nil, err
	}
	var tasks []checkins.MessageTask
	for _, task := range read {
		if task.underWay {
			tasks = append(tasks, checkins.MessageTask{ID: task.id, Name: task.name})
		}
	}
	return tasks, nil
}

func visibleReminderCheckIn(ctx context.Context, q core.Queryer, id string, credential []byte, issueKey string) error {
	defer core.AuthTimeOf(ctx).Span()()
	var found int
	return q.QueryRow(ctx, `select 1 `+visibleCheckInReminder, id, credential, issueKey).Scan(&found)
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

func (s *Server) canReplayCheckInReminder(w http.ResponseWriter, r *http.Request) bool {
	input := core.V2Body[recordCheckInReminderInput](r)
	return s.checkInNamesCaller(w, r, input.CheckInID, input.Actor, checkInReminderOtherSession)
}

// checkInNamesCaller is whether the check-in that id names on the issue in the path names the
// caller's session now. A repeat under an Idempotency-Key reads this again before it gives its
// kept answer.
func (s *Server) checkInNamesCaller(w http.ResponseWriter, r *http.Request, id string, actor *model.Actor, otherSession func(string) error) bool {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	session, _, err := s.ResolveSessionOfAnyLength(r, caller, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	ctx, issueKey := r.Context(), r.PathValue("key")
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
		err = otherSession(id)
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
