package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// heldEventColumns are eventSelect's columns over heldEventJoins: the project they answer is
// eventSelect's, which only the event's own document gives.
const heldEventColumns = `e.id, e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, case when e.artifact_id is not null then (select ar.project_key from artifacts ar where ar.id = e.artifact_id) end, ''), e.seq, e.type, e.actor, e.notify, e.created_at, e.payload`

// heldEventJoins are the rows the event log's cheap pass reads every event e through: its issue i.
// The pass reads an event's document only for an event of no issue and no project
// (heldEventDocumentHas), since a join would probe artifacts for every event the pass reads. The
// issue comes through a lateral subquery that ends in offset 0, which Postgres cannot prove
// unique: on a unique join it plans no Memoize while the pass's clause is evaluated at that join,
// and probes issues_pkey for every event rather than once for each issue.
const heldEventJoins = `
		left join lateral (select i.project_key from issues i where i.key = e.issue_key offset 0) i on true`

// heldEventDocument is the document an event e is read by: the event's own or, for a published
// reference, the document the reference publishes. A payload names a document by its id as text,
// which reads the table's primary key only as a uuid (store.CanonicalUUID: a value of any other
// spelling, which no id's text equals, names no row).
var heldEventDocument = `coalesce(e.artifact_id, case when e.type = 'references.published' then ` +
	store.CanonicalUUID("(e.payload->>'artifact_id')") + ` end)`

// heldEventDocumentHas passes an event whose document (heldEventDocument), aliased ar, passes
// condition. The offset 0 keeps the test a probe of artifacts_pkey for each event that reaches it:
// without it Postgres may hash every document for the statement instead.
func heldEventDocumentHas(condition string) string {
	return `exists (select from artifacts ar where ar.id = ` + heldEventDocument + ` and ` + condition + `
		offset 0)`
}

// eventLogPassClause and eventLogPassJudged are the event log's cheap pass, for the viewer bound
// at $3 (eventLogPage.pass). The log reads an event by what owns it:
//   - an issue's or a project's event, by that project (access.ProjectClause);
//   - a document's or a conversation file's, by the document (access.DocumentClause), and one whose
//     document no row holds, by nothing;
//   - an event of no owner, by what it is about. A late index's publication is read by the document
//     it publishes (ar). A message's event (message.*) is read by its message: a receipt names the
//     message under message_id, and every other one is the message, under id. A broadcast's copy is
//     read by the broadcast (access.BroadcastClause), and every other message by
//     access.MessageClause. A person's mark on a session's conversation is read by
//     access.OpenClause and by that session (access.SessionClause). Every other one, a priority's
//     or a group's write, is read by access.OpenClause, so a restricted member reads none of them.
//
// The pass decides every event that rule decides without the session rule, and passes the others
// undecided (eventLogPassJudged false) to eventLogJudgment: a conversation's file, a message's
// event, and an open caller's mark on a session's conversation. It binds no clause that calls the
// session rule functions, whose stored bodies its planner would otherwise read at each call site.
var (
	eventLogPassClause = `(case
		when e.issue_key is not null or e.project_key is not null then ` +
		access.ProjectClause("coalesce(e.project_key, i.project_key)", "$3") + `
		when e.artifact_id is not null or e.type = 'references.published' then ` +
		heldEventDocumentHas(access.DocumentClauseOver("ar", "true", "$3")) + `
		when e.type like 'message.%' then true
		else ` + access.OpenClause("$3") + `
	end)`
	eventLogPassJudged = `(case
		when e.issue_key is not null or e.project_key is not null then true
		when e.artifact_id is not null or e.type = 'references.published' then not ` +
		heldEventDocumentHas("ar.project_key is null") + `
		when e.type like 'message.%' then false
		when e.type = 'user_agent_state.updated' then not ` + access.OpenClause("$3") + `
		else true
	end)`
)

// eventLogJudgment answers which of the events $1, which the cheap pass left undecided, the
// viewer bound at $2 sees, by the rule eventLogPassClause states. It reads each event's rows once
// (pending), each by its primary key, since $1 holds at most one pass's events (eventLogPassRows)
// and a hash of the whole table would read every row of it, with the parties of the conversation
// each is judged by, and judges each conversation, broadcast and session those events name once,
// however many of them name it (judgedConversations), since the session rule functions run once a
// call and Postgres keeps no answer of theirs from one row to the next.
var eventLogJudgment = `
	with pending as materialized (
		select e.id, e.issue_key, e.project_key as event_project, e.artifact_id, e.type, e.payload->>'session_id' as agent_session,
			i.project_key as issue_project, ar.id as document_id, ar.project_key, ar.session_id,
			seen_message.id as message_id, seen_message.issue_key as message_issue, seen_message.broadcast_id,
			case when ar.id is not null and ar.project_key is null then ` + access.DocumentPartiesSQL("ar") + `
				when seen_message.id is not null and seen_message.issue_key is null and seen_message.broadcast_id is null then ` +
	access.MessagePartiesSQL("seen_message.id::text") + ` end as parties
		from events e
		left join lateral (select i.project_key from issues i where i.key = e.issue_key offset 0) i on true
		left join lateral (select ar.id, ar.project_key, ar.session_id from artifacts ar
			where ar.id = coalesce(e.artifact_id, case when e.type = 'references.published' then ` +
	store.CanonicalUUID("(e.payload->>'artifact_id')") + ` end) offset 0) ar on true
		left join lateral (select m.id, m.issue_key, m.broadcast_id from messages m
			where m.id = case when e.type like 'message.%' then ` +
	store.CanonicalUUID("coalesce(e.payload->>'message_id', e.payload->>'id')") + ` end offset 0) seen_message on true
		where e.id = any($1::bigint[])
	),
	` + judgedConversations(`select distinct pending.parties from pending where pending.parties is not null`, "$2") + `,
	broadcasts as materialized (
		select broadcast_id, ` + access.BroadcastClause("broadcast.broadcast_id", "$2") + ` as readable
		from (select distinct pending.broadcast_id from pending where pending.broadcast_id is not null) broadcast
	),
	agent_sessions as materialized (
		select session_id, ` + access.SessionClause("agent_session.session_id", "$2") + ` as readable
		from (select distinct pending.agent_session as session_id from pending where pending.type = 'user_agent_state.updated') agent_session
	)
	select pending.id from pending cross join lateral (select pending.message_issue as issue_key) message
	where case
		when pending.issue_key is not null or pending.event_project is not null then ` +
	access.ProjectClause("coalesce(pending.event_project, pending.issue_project)", "$2") + `
		when pending.artifact_id is not null or pending.type = 'references.published' then pending.document_id is not null and ` +
	access.DocumentClauseOver("pending", judgedConversation("pending.parties"), "$2") + `
		when pending.type like 'message.%' then pending.message_id is not null and case when pending.broadcast_id is null then ` +
	access.MessageClauseOver("message", judgedConversation("pending.parties"), "$2") + `
			else coalesce((select readable from broadcasts where broadcasts.broadcast_id = pending.broadcast_id), false) end
		when pending.type = 'user_agent_state.updated' then ` + access.OpenClause("$2") + ` and coalesce((select readable from agent_sessions
			where agent_sessions.session_id is not distinct from pending.agent_session), false)
		else ` + access.OpenClause("$2") + `
	end`

// eventLogPage is one page of the event log for a caller that does not see every row: the events
// in (after, through], below before where it is set, in id order, descending where descending is,
// past the first offset of those the caller sees, and at most limit of them.
type eventLogPage struct {
	after, through int64
	before         *int64
	descending     bool
	limit, offset  int
}

// eventLogPassRows bounds the events one cheap pass reads, and so the ids one eventLogJudgment
// judges.
var eventLogPassRows = maxEventReplay

// pass is the page's cheap pass over at most limit events past after and below before, in the
// page's order, which the viewer bound as viewer sees or eventLogPassClause cannot decide: columns
// of each, then whether the pass decided it. It reads no event of a child the viewer does not see
// (hiddenChildEvent), so the offset's rounds and the page's count none of them.
func (page eventLogPage) pass(columns string, after int64, before *int64, viewer []byte, limit int) (string, []any) {
	arguments := []any{after, page.through, viewer, limit}
	statement := `select ` + columns + `, ` + eventLogPassJudged + `
		from events e` + heldEventJoins + `
		where e.id > $1 and e.id <= $2 and ` + eventLogPassClause + ` and not ` + hiddenChildEvent("e", "$3")
	if before != nil {
		arguments = append(arguments, *before)
		statement += ` and e.id < $5`
	}
	direction := "asc"
	if page.descending {
		direction = "desc"
	}
	return statement + ` order by e.id ` + direction + ` limit $4`, arguments
}

// readSeenEventLog reads page for viewer, who does not see every row, so the page holds only the
// events viewer sees and limit and offset count only those. Each round reads at most
// eventLogPassRows of the next events of the page's range by the cheap pass (eventLogPage.pass),
// judges those it left undecided in one more statement (eventLogJudgment), and moves past what it
// read, until the range ends. The rounds before the page read ids alone and count the events viewer
// sees until offset of them are behind; the page's rounds read the events and keep those viewer
// sees, until limit of them are kept. A page of events the cheap pass decides, at offset 0, is one
// statement.
func (s *server) readSeenEventLog(ctx context.Context, who model.Actor, viewer model.Viewer, page eventLogPage) ([]model.Event, error) {
	seen := access.VisibilityArgument(viewer)
	after, before := page.after, page.before
	moveTo := func(id int64) {
		if page.descending {
			before = &id
		} else {
			after = id
		}
	}
	for skipped := 0; skipped < page.offset; {
		ask := min(page.offset-skipped, eventLogPassRows)
		statement, arguments := page.pass("e.id", after, before, seen, ask)
		rows, err := s.deps.Store.Pool.Query(ctx, statement, arguments...)
		if err != nil {
			return nil, err
		}
		read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[passedEvent])
		if err != nil {
			return nil, err
		}
		sees, err := judgeUndecided(ctx, s.deps.Store.Pool, read, seen)
		if err != nil {
			return nil, err
		}
		for _, event := range read {
			if !sees(event) {
				continue
			}
			skipped++
			if skipped == page.offset {
				moveTo(event.ID)
				break
			}
		}
		if skipped < page.offset {
			if len(read) < ask {
				return []model.Event{}, nil
			}
			moveTo(read[len(read)-1].ID)
		}
	}
	events := []model.Event{}
	for len(events) < page.limit {
		ask := min(page.limit-len(events), eventLogPassRows)
		statement, arguments := page.pass(heldEventColumns, after, before, seen, ask)
		read, judged, err := scanEventRows(ctx, s.deps.Store.Pool, statement, true, arguments...)
		if err != nil {
			return nil, err
		}
		passed := make([]passedEvent, len(read))
		for index, event := range read {
			passed[index] = passedEvent{ID: event.ID, Judged: judged[index]}
		}
		sees, err := judgeUndecided(ctx, s.deps.Store.Pool, passed, seen)
		if err != nil {
			return nil, err
		}
		for index, event := range read {
			if sees(passed[index]) {
				events = append(events, event)
			}
		}
		if len(read) < ask {
			break
		}
		moveTo(read[len(read)-1].ID)
	}
	if err := s.attachEventFields(ctx, who, events); err != nil {
		return nil, err
	}
	return events, nil
}

// passedEvent is one event a cheap pass read: its id, and whether the pass decided it.
type passedEvent struct {
	ID     int64
	Judged bool
}

// judgeUndecided judges over q, by eventLogJudgment for the viewer bound as viewer, the events of
// read the cheap pass left undecided, and answers whether viewer sees an event of read.
func judgeUndecided(ctx context.Context, q queryer, read []passedEvent, viewer []byte) (func(passedEvent) bool, error) {
	var undecided []int64
	for _, event := range read {
		if !event.Judged {
			undecided = append(undecided, event.ID)
		}
	}
	visible := map[int64]bool{}
	if len(undecided) > 0 {
		rows, err := q.Query(ctx, eventLogJudgment, undecided, viewer)
		if err != nil {
			return nil, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			visible[id] = true
		}
	}
	return func(event passedEvent) bool { return event.Judged || visible[event.ID] }, nil
}
