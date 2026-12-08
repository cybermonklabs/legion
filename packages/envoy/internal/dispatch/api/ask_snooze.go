package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/failpoint"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Snoozing an Inbox row is a human's own view state, like the Agents page's Clear: the ask
// stays open, stays listed, and reaches everyone else unchanged, while this viewer's Inbox
// folds it away until snoozed_until. The routes need the person scope (their routes' OAuthScopes) because
// the Inbox does; a session has no inbox to snooze a row out of.
//
// No job ever wakes a snoozed row. GET /api/v1/inbox carries snoozed_until on the row, and
// /api/v2 carries it on the caller's ask mark (include=mark on GET /api/v2/asks, /api/v2/asks/{id},
// /api/v2/issues/{key}/asks and /api/v2/artifacts/{id}/asks, and GET /api/v2/me/marks and
// /api/v2/me/marks/{kind}/{id}); the reader decides from it, so the moment a snooze passes the row
// is an ordinary row again on the next read.
//
// The row is keyed on the canonical login, not on the actor id: rows written before every
// identity lowercased the person it names can carry another casing of the same email, so keying
// on the actor id raw could give one person two snooze sets. model.CanonicalLogin is the form
// issues store assignees in and the form inboxAssigneeFilter compares against.
//
// A snooze or an un-snooze moves only its writer's Inbox, so it announces itself only to that
// person's other tabs and devices: it appends `user_state.updated` (askSnoozeEvent), the event a
// person's own pin, read mark and dismissal already append, with `changed: ["snoozed"]` and the
// writer's login alone, since every signed-in feed carries it. A write that moves nothing - a
// snooze to the moment the row already holds, an un-snooze of a row nobody snoozed - appends
// nothing, since each event refetches the Inbox in every tab the person has open.

// userAskSnooze is one row's snooze for the calling human: when the Inbox stops folding it
// away. The Inbox's "Until I clear it" is this timestamp set far enough out that only the
// reader's own un-snooze brings the row back.
type userAskSnooze struct {
	SnoozedUntil string `json:"snoozed_until"`
}

// askSnoozeInput is the body of PUT /api/v1/me/asks/{id}/snooze.
type askSnoozeInput struct {
	SnoozedUntil *string `json:"snoozed_until" required:"true"`
}

// PUT /api/v1/me/asks/{id}/snooze
func (s *server) putAskSnooze(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var input askSnoozeInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.SnoozedUntil == nil {
		writeError(w, r, apicode.SnoozeInput, "snoozed_until is required")
		return
	}
	snoozedUntil, err := time.Parse(time.RFC3339, *input.SnoozedUntil)
	if err != nil {
		writeError(w, r, apicode.SnoozeInput, "snoozed_until must be an RFC3339 timestamp")
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	stored, event, at, err := s.snoozeAskIn(r.Context(), tx, actor, askID, snoozedUntil)
	if err == nil {
		err = s.announceAskSnooze(r.Context(), tx, event, at)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, userAskSnooze{SnoozedUntil: timestampValue(stored)})
}

// snoozeAskIn folds, in tx, the ask askID names away from actor's Inbox until snoozedUntil,
// replacing the snooze it held, and answers the snooze as stored and, where it moved, the event
// that announces it (askSnoozeEvent) with the snoozed tuple the write states from actor's node
// (inboxEvent), for its caller to append, and the transaction's now(), the moment that node is
// made at: the work of PUT /api/v1/me/asks/{id}/snooze and of an ask mark's write under /api/v2
// once each has read the moment. A moment that has passed is 400 SNOOZE_INPUT and an ask that does
// not exist 404 NOT_FOUND, each writing nothing.
func (s *server) snoozeAskIn(ctx context.Context, tx pgx.Tx, actor model.Actor, askID string, snoozedUntil time.Time) (time.Time, *inboxEvent, time.Time, error) {
	// A snooze that has already passed would fold nothing away, so it is refused. "Passed" is
	// judged against the database's now(), in the statement that reads the ask: each process's
	// host keeps its own clock, and the Inbox compares a snooze with now when it reads it. The
	// bound allows no skew: the Inbox's presets are its own to keep clear of it, and the one that
	// can land near midnight keeps a few seconds of today in hand rather than naming a moment this
	// could refuse. A past moment is refused first, whatever ask it names; then an unknown ask
	// reads as absent, a 404.
	//
	// The same statement reads the ask's project (askProjectRead), and the project's owner lock is
	// taken before the row is written, as writeUserIssueStateIn takes its issue's: it is the lock
	// the event's append takes, and an ask mark under /api/v2 takes it before it writes this row
	// (lockMarkProjects), so a snooze that wrote the row first would hold the row that mark waits
	// for while it waited for the project the mark holds
	// (TestAV1SnoozeAndAV2AskMarkOfOnePersonAtOnceBothLand).
	var future bool
	var project *string
	if err := tx.QueryRow(ctx, `select $2::timestamptz > now(), (`+askProjectRead+`)`, askID, snoozedUntil).Scan(&future, &project); err != nil {
		return time.Time{}, nil, time.Time{}, err
	}
	if !future {
		return time.Time{}, nil, time.Time{}, errorf(apicode.SnoozeInput, "snoozed_until must be in the future")
	}
	if project == nil {
		return time.Time{}, nil, time.Time{}, errorf(apicode.NotFound, "no ask %s", askID)
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(*project)); err != nil {
		return time.Time{}, nil, time.Time{}, err
	}
	// The ask is selected rather than its id inserted, so an ask gone since that read stores
	// nothing and reads as absent - a 404 - instead of the foreign key's 500. previous is the row
	// as it stands once locked `for no key update`, which the insert's own select reads before it
	// writes (the join), so it is the version the conflict arm then compares with and updates: a
	// snooze another request committed after this statement's snapshot was taken is waited for and
	// read, rather than the snapshot's older row, so a snooze to the moment the row already holds is
	// known to move nothing and every other one states its tuple. A snooze that moves the row marks
	// it at its snoozed_until, the moment of its snoozed tuple (decision 13), where the mark fits the
	// store ($4, markFits); one that moves nothing leaves the row's marker as it was, since it states
	// no tuple.
	var stored, previous *time.Time
	var ask *string
	var at time.Time
	if err := tx.QueryRow(ctx, `
		with previous as (
			select snoozed_until from user_ask_snooze where login = $1 and ask_id = $2
			for no key update
		), snoozed as (
			insert into user_ask_snooze (login, ask_id, snoozed_until, tuples_stored_at)
			select $1, a.id, $3::timestamptz, case when $4::boolean then $3::timestamptz end
			from asks a left join previous on true
			where a.id = $2
			on conflict (login, ask_id) do update set
				snoozed_until = excluded.snoozed_until,
				tuples_stored_at = case when user_ask_snooze.snoozed_until is distinct from excluded.snoozed_until
				                        then excluded.tuples_stored_at else user_ask_snooze.tuples_stored_at end
			returning snoozed_until, ask_id::text
		)
		select (select snoozed_until from snoozed), (select snoozed_until from previous), (select ask_id from snoozed), now()
	`, model.CanonicalLogin(actor.ID), askID, snoozedUntil, markFits(actor)).Scan(&stored, &previous, &ask, &at); err != nil {
		return time.Time{}, nil, time.Time{}, err
	}
	if stored == nil {
		return time.Time{}, nil, time.Time{}, errorf(apicode.NotFound, "no ask %s", askID)
	}
	if previous != nil && previous.Equal(*stored) {
		return *stored, nil, at, nil
	}
	return *stored, &inboxEvent{
		event: askSnoozeEvent(actor, *project),
		marks: []graphstore.Tuple{personMark(actor, graphstore.TupleSnoozed, graphstore.KindAsk, *ask, *stored, true, graphstore.LatestEvent)},
	}, at, nil
}

// DELETE /api/v1/me/asks/{id}/snooze
func (s *server) deleteAskSnooze(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, at, err := s.unsnoozeAskIn(r.Context(), tx, actor, askID)
	if err == nil {
		err = s.announceAskSnooze(r.Context(), tx, event, at)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// unsnoozeAskIn ends, in tx, actor's snooze of the ask askID names, and answers, where there was
// one, the event that announces it with the retraction of its snoozed tuple at the moment of the
// delete (inboxEvent), and the transaction's now(), the moment the person node of that retraction
// is made at: the work of DELETE /api/v1/me/asks/{id}/snooze and of an ask mark's write under
// /api/v2 that writes snoozed_until null. Un-snoozing a row that is not snoozed is the state the
// caller asked for, so it is no refusal, and it announces nothing.
func (s *server) unsnoozeAskIn(ctx context.Context, tx pgx.Tx, actor model.Actor, askID string) (*inboxEvent, time.Time, error) {
	// The ask's project's owner lock before the row, as snoozeAskIn takes it. An ask that does not
	// exist holds no snooze to end.
	var project *string
	if err := tx.QueryRow(ctx, `select (`+askProjectRead+`)`, askID).Scan(&project); err != nil || project == nil {
		return nil, time.Time{}, err
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(*project)); err != nil {
		return nil, time.Time{}, err
	}
	var ask string
	var at time.Time
	err := tx.QueryRow(ctx, `
		delete from user_ask_snooze where login = $1 and ask_id = $2
		returning ask_id::text, now()
	`, model.CanonicalLogin(actor.ID), askID).Scan(&ask, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	return &inboxEvent{
		event: askSnoozeEvent(actor, *project),
		marks: []graphstore.Tuple{personMark(actor, graphstore.TupleSnoozed, graphstore.KindAsk, ask, at, false, graphstore.LatestEvent)},
	}, at, nil
}

// announceAskSnooze ends a snooze's or an un-snooze's own transaction: where the write moved
// anything it appends event's event in tx, and its marks, the snoozed tuple or its retraction the
// write states, caused by graphstore.LatestEvent, under that event (graphstore.QueueFromPerson),
// in one batch whose person node is made at at, the transaction's now(); the failure point between
// the snooze's row and the mark (failpoint.AskSnooze) is decided before the batch is sent and
// queued between the two. It then commits and publishes the event. An ask mark's write under
// /api/v2 appends the same event and marks with its other marks' (writeMarksIn).
func (s *server) announceAskSnooze(ctx context.Context, tx pgx.Tx, event *inboxEvent, at time.Time) error {
	if event == nil {
		return tx.Commit(ctx)
	}
	fails := failpoint.Planned(ctx, failpoint.AskSnooze)
	written, err := s.appendEventThen(ctx, tx, event.event, func(b *store.WriteBatch) error {
		failpoint.Queue(b, fails)
		graphstore.QueueFromPerson(b, at, event.marks)
		return nil
	})
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	s.publish(ctx, written)
	return nil
}

// askProjectRead is the project of the ask $1 names, its issue's or its document's: the project
// that owns the event a snooze or an un-snooze of the ask appends (askSnoozeEvent), and the one a
// person's Rewrite or Define of the ask is recorded on. It is read in two ways. A snooze and an
// un-snooze read it as a scalar subquery, `select (` + askProjectRead + `)`, whose one row holds
// null where no ask has that id. readAskProject reads it as a whole statement, which answers no
// row there, pgx.ErrNoRows.
const askProjectRead = `
	select coalesce(i.project_key, ar.project_key)
	from asks a
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	where a.id = $1`

// readAskProject is the project of the ask id, read on q as askProjectRead's whole statement: ""
// for an ask on no project, and pgx.ErrNoRows where no ask has the id. A person's Rewrite
// (startAskRewrite) and Define (defineSubject) read it.
func readAskProject(ctx context.Context, q queryer, id string) (string, error) {
	var project *string
	if err := q.QueryRow(ctx, askProjectRead, id).Scan(&project); err != nil {
		return "", err
	}
	if project == nil {
		return "", nil
	}
	return *project, nil
}

// askSnoozeEvent is the `user_state.updated` a snooze or an un-snooze of an ask appends, owned by
// the ask's project (askProjectRead) as every `user_state.updated` is. It carries the writer's
// login and `changed: ["snoozed"]`, and nothing else: every signed-in person's stream replays it,
// so it names neither the ask nor any issue state of the writer's, and the writer's other tabs
// refetch their whole Inbox from it.
func askSnoozeEvent(actor model.Actor, project string) model.Event {
	return projectOwner(project).event("user_state.updated", actor, map[string]any{
		"login":   model.CanonicalLogin(actor.ID),
		"changed": []string{"snoozed"},
	})
}
