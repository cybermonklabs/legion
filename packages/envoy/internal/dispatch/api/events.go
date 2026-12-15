package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// maxEventPage is the most events one page of an issue's or a document's event log holds,
	// and its default.
	maxEventPage = 200
	// maxEventReplay is the most events one page of the global event log holds: the relay's read
	// (readEventsAfterIDOnLog) and GET /api/v1/events/log (readEventsAfterID) page through the log
	// at it, GET /api/v2/events through a read of its own (listEventLogV2), and it is both routes'
	// default and largest limit (parseEventLimit, and the List of route_api_v2_events+get.go). An
	// events subscription's catch-up pages readEventsAfterID at maxLiveReplay instead, the bound its
	// resume is replayed within (replayThrough in live_events.go).
	maxEventReplay = 1000
)

const eventSelect = `select e.id, e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''), e.seq, e.type, e.actor, e.notify, e.created_at, e.payload
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id`

// listIssueEvents answers an issue's activity feed under an ETag of metadata alone: every append
// to this feed advances the issue's last_seq in the append's own transaction (events.Broker), so
// the issue row this is the feed of, that column, the paging query that chooses the page and the
// variant lines both lists' ETags carry are the whole of what decides the page. The feed's
// validator is therefore read before the page is: a reader holding the ETag is answered 304 for
// one short statement, and one that is not is answered from the kept bytes when the cache holds
// them, having built, encoded and compressed nothing (list_answers.go).
//
// What the validator does not cover is the handful of fields an ask event's payload is given at
// read time from rows elsewhere (attachAskEventFields). The validator decides both answers this
// route gives: the 304 a reader holding the ETag is answered, and the kept bytes
// (listAnswers.answer) a reader who sends no validator at all is written, which is a fresh page
// load. So what follows is what either reader can be shown after it moved, and before this
// change a fresh load always read all of it current.
//
// Each field, and what moves it:
//
//   - referenced_by_count, the edges that point at the ask. An inbound backlink is counted on
//     the write that makes it, which is another issue's comment, message or document, and that
//     write moves that issue's sequence and no sequence of this one. It can be stale. The count
//     is also read as the acting person (refs.QueueBacklinkCounts, which drops an edge whose
//     source that person may not see), while this key names no person, so the kept bytes carry
//     the count the reader that filled them was given. Every node Dispatch writes today is
//     visible to everyone who may read its project (refs/visibility.go), so the two readings
//     are one; a node kind reserved for its author would have to be named in this key.
//   - The part ids of the options and the answer, and the ask's part revision, from ask_blocks.
//     Every write of an ask indexes its parts in the transaction that appends the ask's event
//     (queueAskParts, over docs.Ledger.QueueAskParts, which reviews.go reaches as the ask routes
//     do, through asks.go, ask_transitions.go, issue_ask_lifecycle.go and write_queue.go, and the
//     docs package's planAskPartsCounted for the asks it writes itself: a settlement's block asks,
//     an approval request's rewording and its carry's answer), so an ask's own writes move these
//     and last_seq together. The one write that does not is the indexing of an ask the index
//     owes - one written before its parts were indexed at all - which the block index pass makes
//     on no event (refs.IndexOwedItemBlocks, docs/block_index.go): until that pass runs, a
//     payload carries no part ids and no revision, and the page that was kept after it goes on
//     carrying none.
//   - anchor_artifact and approval_artifact: the project, slug, name and is_primary of the
//     document an ask anchors or asks approval of (attachAskDocumentArtifacts). A document's
//     rename, re-slug or primary flag moves the sequence of the issue that document belongs to,
//     which is this issue only when the ask names a document of its own. An ask that anchors a
//     document on another issue can be stale.
//   - opened_event_id is the id of the ask.opened event itself, written once and never moved.
//
// Each of those lasts exactly as long as the validator does, for the 304 and the kept bytes
// alike: the next event of this issue moves last_seq, which is a new ETag and so a new kept
// entry, and the read behind it attaches all of them again. An entry the cache evicts and a
// restart end it sooner. Those fields are an ask's own facts rather than the feed's, and the
// Inbox, the ask read and the issue read answer them fresh, from no kept list.
//
// A page at a cut is read whole every time. It reads no validator of metadata, since the issue's
// sequence at the cut does not move for a post deleted after the cut, which the page then reads
// as deleted, and it reads nothing kept, which holds present answers under keys that name no cut.
// It goes out under an ETag over the cut and its own bytes, and is kept under no key
// (writePastListAnswer). It leaves out what the records at the cut do not give
// (eventPageAtTheCut).
//
// The gate answers an issue its caller does not see as missing (sightPath), and every event of
// the feed is the issue's own. A payload can still name a row the caller does not see - a blocker or
// a child of another project, or a session, a role or a person - and the page leaves each such name
// out (leaveOutHiddenNames). Whom a caller may see moves with no event of this issue (a session's
// pairs and listener record, a person's member kind), so no validator of metadata can vouch for a
// page with those names left out: a caller that does not see every row is answered by
// writeHeldFeedAnswer, which keeps the page with every name it holds and leaves out on each request
// what that caller may not see then.
func (s *server) listIssueEvents(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	options, err := parseEventListOptions(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, holds, err := s.heldViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := wantsDisplayTrees(r)
	cut, atCut := asof.CutFrom(r.Context())
	var key listAnswerKey
	issueHeld := false
	if !atCut {
		lastSeq, createdAt, held, err := s.issueEventSequence(r.Context(), r.PathValue("key"))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		etag := s.eventFeedETag(lastSeq, createdAt, options, trees, eventFeedSight(r, holds))
		if holds {
			s.writeHeldFeedAnswer(w, r, viewer, listAnswerKeyFor(r, eventFeedRoute, r.PathValue("key"), etag), trees, held,
				func() (any, []model.Event, error) {
					events, err := s.readEvents(r.Context(), who, issueOwner(r.PathValue("key")), options)
					if err != nil {
						return nil, nil, err
					}
					reader := s.readDisplayTrees(r.Context(), trees)
					attachEventTrees(events, reader)
					reader.resolve()
					return events, events, nil
				}, decodeKeptEventList)
			return
		}
		if answerNotModified(w, r, etag) {
			return
		}
		key = listAnswerKeyFor(r, eventFeedRoute, r.PathValue("key"), etag)
		if s.listAnswers.answer(w, key) {
			return
		}
		issueHeld = held
	}
	events, err := s.readEvents(r.Context(), who, issueOwner(r.PathValue("key")), options)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if holds {
		if _, err := s.leftOutHiddenNames(r.Context(), viewer, events, true); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	// One pass over the page: the reader takes each payload's texts as the shaping registers
	// them, reads their stored trees in one query and fills what the table did not hold.
	reader := s.readDisplayTrees(r.Context(), trees)
	attachEventTrees(events, reader)
	reader.resolve()
	encoded, err := encodeListAnswer(events)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if atCut {
		s.writePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.writeListAnswer(w, key, encoded, issueHeld)
}

// eventFeedETag hashes what one page of an issue's activity feed is made of: the issue whose feed
// it is, that issue's newest event sequence and the query that pages it, closed with the lines
// both lists' ETags carry (listETag): one line per part, then the hash of them. It names no issue
// key: a validator is compared against the one URL that gave it.
//
// The issue is named by its created_at rather than its key, because the key is the one part of it
// that comes back. last_seq is a counter of the row, so a key taken by a new issue stands at
// sequences the issue before it stood at, and nothing else in the hash would tell the two feeds
// apart: a reader of the new issue would be answered 304, or written the bytes this server kept
// for the old one. That is what the browser harness does between scenarios - it empties `issues`
// and restarts each project's numbering, so every scenario's issues take the keys of the last
// one's (packages/dispatch/e2e/reset.ts) - and it is the reading a restored database gives a
// process that outlived the restore. So the row's birth stamp is hashed in beside the column, as
// the comment list's validator hashes it beside its own counters, which a new issue under the key
// reaches again too (commentListETag). It is the same fact, read the same way, that tells the
// event relay an event log that was reset under its cursor from one that merely went quiet
// (events.EventLogWasReset).
//
// sight is the caller's (eventFeedSight), written only where it is not empty, so the validator of
// a caller that sees every row is the one it was before any row could hide.
func (s *server) eventFeedETag(lastSeq int, createdAt time.Time, options eventListOptions, trees bool, sight string) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "created=%d\nlast_seq=%d\nafter=%d\nbefore=%d\nhas_before=%t\ndescending=%t\nlimit=%d\n",
		createdAt.UnixMicro(), lastSeq, options.after, options.before, options.hasBefore, options.descending, options.limit)
	for _, id := range options.ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	for _, kind := range options.excludeTypes {
		_, _ = fmt.Fprintf(hash, "exclude_type=%s\n", kind)
	}
	if sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", sight)
	}
	return s.listETag(hash, trees)
}

// eventFeedSight is the sight an issue feed's validator names for the caller of r: empty where its
// handler holds nothing (heldViewer), and otherwise the sight its kept entry is keyed by
// (listAnswerSight). The names a payload leaves out depend on what the caller sees, so a
// validator one sight was given never answers 304 to a caller of another, who may have lost a row
// the answer it holds names.
func eventFeedSight(r *http.Request, holds bool) string {
	if !holds {
		return ""
	}
	return listAnswerSight(r.Context())
}

// writeHeldFeedAnswer answers one page of an issue's feed at the present to a caller that does not
// see every row (heldViewer), for listIssueEvents and listIssueEventsV2. The page is kept under key
// with every name it holds (read builds it, decode reads it back), and each request leaves out of
// it what viewer may not see as it stands then (leftOutHiddenNames): a page kept with those names
// left out would go on naming a session, a role or a person the caller has lost since, until the
// issue's next event. Its validator is the page's own (key's etag) closed with each name left out
// (heldFeedETag), so a 304 answers only a caller that holds these bytes. A page that leaves out
// nothing goes out as it was kept. The bytes go out plain, for compressAnswers to compress, and are
// kept under no content coding, since a kept page is read back before it is written.
func (s *server) writeHeldFeedAnswer(w http.ResponseWriter, r *http.Request, viewer model.Viewer, key listAnswerKey, trees, ownerHeld bool,
	read func() (any, []model.Event, error), decode func(listAnswerBytes) (any, []model.Event, error)) {
	key.gzip = false
	var kept listAnswerBytes
	reused := false
	if s.listAnswers != nil {
		kept, reused = s.listAnswers.Get(key)
	}
	var body any
	var events []model.Event
	var err error
	if reused {
		body, events, err = decode(kept)
	} else {
		body, events, err = read()
		if err == nil && ownerHeld {
			if kept, err = encodeListAnswer(body); err == nil {
				s.listAnswers.keep(key, kept)
			}
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	hidden, err := s.leftOutHiddenNames(r.Context(), viewer, events, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if answerNotModified(w, r, s.heldFeedETag(key.etag, hidden, trees)) {
		return
	}
	encoded := kept
	if encoded == nil || !hidden.empty() {
		if encoded, err = encodeListAnswer(body); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if reused {
		s.listAnswers.writes.Add(1)
	}
	writeListAnswerBytes(w, false, encoded)
}

// heldFeedETag is the validator writeHeldFeedAnswer answers under: the kept page's own (page)
// closed with each name the page leaves out for its caller, by kind, so it moves whenever what the
// caller may see of the page's names does, which no event of the issue marks.
func (s *server) heldFeedETag(page string, hidden rowNames, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "page=%s\n", page)
	for kind, names := range hidden {
		for _, name := range slices.Sorted(maps.Keys(names)) {
			_, _ = fmt.Fprintf(hash, "hidden=%d %q\n", kind, name)
		}
	}
	return s.listETag(hash, trees)
}

// keptEvent is one event of a kept page of an issue's feed as it is read back: its payload is the
// JSON the page was written with, where model.Event's own, an interface, would decode into a map
// and be written again with its fields in another order.
type keptEvent struct {
	model.Event
	Payload json.RawMessage `json:"payload"`
}

// eventsOfKept is the events items hold, each with the payload it was kept with, and nil for nil, as
// the page was written.
func eventsOfKept(items []keptEvent) []model.Event {
	if items == nil {
		return nil
	}
	events := make([]model.Event, len(items))
	for index, item := range items {
		events[index] = item.Event
		events[index].Payload = item.Payload
	}
	return events
}

// decodeKeptEventList reads back a kept page of GET /api/v1/issues/{key}/events: a list of events.
func decodeKeptEventList(kept listAnswerBytes) (any, []model.Event, error) {
	var items []keptEvent
	if err := json.Unmarshal(kept, &items); err != nil {
		return nil, nil, fmt.Errorf("read the kept page of an issue's events: %w", err)
	}
	events := eventsOfKept(items)
	return events, events, nil
}

// decodeKeptEventPage reads back a kept page of GET /api/v2/issues/{key}/events: a page of events.
func decodeKeptEventPage(kept listAnswerBytes) (any, []model.Event, error) {
	var read page[keptEvent]
	if err := json.Unmarshal(kept, &read); err != nil {
		return nil, nil, fmt.Errorf("read the kept page of an issue's events: %w", err)
	}
	events := eventsOfKept(read.Items)
	return page[model.Event]{Items: events, Total: read.Total, Limit: read.Limit, Offset: read.Offset}, events, nil
}

// issueEventSequence is the newest event sequence of the issue key names and the created_at that
// tells that issue from the next one to take its key, with whether any issue holds that key at
// all. A key no issue holds reads zero for both, and its feed is the empty page readEvents
// answers rather than a refusal; the server keeps that page under no key, since the key is the
// path the caller spelled (writeListAnswer). Every append to the issue advances the column in
// the append's own transaction (events/broker.go), and nothing moves the stamp, so this one
// statement is the whole of what the feed's validator reads.
func (s *server) issueEventSequence(ctx context.Context, key string) (int, time.Time, bool, error) {
	var lastSeq int
	var createdAt time.Time
	err := s.deps.Store.Pool.QueryRow(ctx,
		`select last_seq, created_at from issues where key = $1`, key).Scan(&lastSeq, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, false, nil
	}
	if err != nil {
		return 0, time.Time{}, false, fmt.Errorf("read the issue's event sequence: %w", err)
	}
	return lastSeq, createdAt, true, nil
}

// listEventLog pages the event log by id, whatever owns each event: an issue, a document, a
// project or nothing. It answers the events after ?after= (default 0) in ascending id order, at
// most ?limit= of them. A caller that does not see every row (heldViewer) is answered the events
// it sees (readSeenEventLog, so limit counts only those), each with the names of the rows it does
// not see left out of its payload (leaveOutHiddenNames).
//
// Ids are not commit order (events.Broker.Append), so a caller that pages by the id of the last
// row it was answered would step over a lower id still open and never see it. The page is
// therefore capped at the safe horizon, at or below which every event is final, the same cap and
// the same wait GET /api/v1/references?since= reads under (sinceHorizon): every event committed
// before the request stands at or below it, so paging to the end of this answer skips nothing.
// At a cut the page also ends at the newest event id at the cut (newestEventIDAtTheCut). The wait
// for the horizon runs with no cut: it reads no table as it stood at the cut, and where the
// horizon observes through the shared pool, which binds each statement under a cut, the begin of
// its observation would be refused.
func (s *server) listEventLog(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	after, err := parseNonNegativeInt(query.Get("after"), "after")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	limit, err := parseEventLimit(query.Get("limit"), maxEventReplay)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, holds, err := s.heldViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	through, err := s.sinceHorizon(asof.WithoutCut(r.Context()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		newest, err := s.newestEventIDAtTheCut(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		through = min(through, newest)
	}
	var events []model.Event
	if holds {
		events, err = s.readSeenEventLog(r.Context(), who, viewer, eventLogPage{after: after, through: through, limit: limit})
	} else {
		events, err = s.readEventsAfterID(r.Context(), who, after, through, limit)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if holds {
		if err := s.leaveOutHiddenNames(r.Context(), viewer, events); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, events)
}

func parseEventListOptions(r *http.Request) (eventListOptions, error) {
	query := r.URL.Query()
	hasBefore := query.Has("before")
	if hasBefore && strings.TrimSpace(query.Get("before")) == "" {
		return eventListOptions{}, errorf(apicode.InvalidQuery, "before must be an integer from 0 to %d", maxIntegerColumn)
	}
	after, err := parseEventPosition(query.Get("after"), "after")
	if err != nil {
		return eventListOptions{}, err
	}
	before, err := parseEventPosition(query.Get("before"), "before")
	if err != nil {
		return eventListOptions{}, err
	}
	ids, err := parseEventIDs(query.Get("ids"))
	if err != nil {
		return eventListOptions{}, err
	}
	descending, err := parseEventOrder(query.Get("order"))
	if err != nil {
		return eventListOptions{}, err
	}
	limit, err := parseEventLimit(query.Get("limit"), maxEventPage)
	if err != nil {
		return eventListOptions{}, err
	}
	excludeTypes, err := parseEventExcludeTypes(query.Get("exclude_types"))
	if err != nil {
		return eventListOptions{}, err
	}
	if query.Has("after") && (hasBefore || descending) {
		return eventListOptions{}, errorf(apicode.InvalidQuery, "after cannot be combined with before or order=desc")
	}
	return eventListOptions{
		after:        after,
		before:       before,
		hasBefore:    hasBefore,
		descending:   descending || hasBefore,
		ids:          ids,
		limit:        limit,
		excludeTypes: excludeTypes,
	}, nil
}

type eventListOptions struct {
	after      int64
	before     int64
	hasBefore  bool
	descending bool
	ids        []int64
	limit      int
	// excludeTypes are the event types the page leaves out, sorted with no repeat
	// (parseEventExcludeTypes); nil leaves out none.
	excludeTypes []string
}

// excludeTypesCondition is the where-clause condition that leaves options.excludeTypes out of a
// readEvents statement, and that statement's arguments with the type list appended, which the
// condition names by its place. readEvents puts it before order by and limit, so a page counts
// only the events it keeps. With no excluded type it adds neither, and the statement is the one
// it was without the filter.
func (options eventListOptions) excludeTypesCondition(arguments ...any) (string, []any) {
	if len(options.excludeTypes) == 0 {
		return "", arguments
	}
	arguments = append(arguments, options.excludeTypes)
	return fmt.Sprintf(" and not (e.type = any($%d))", len(arguments)), arguments
}

func (s *server) readEvents(ctx context.Context, who model.Actor, owner owner, options eventListOptions) ([]model.Event, error) {
	var predicate, ownerValue string
	switch {
	case owner.IssueKey != nil:
		predicate, ownerValue = "e.issue_key = $1", *owner.IssueKey
	case owner.ArtifactID != nil:
		predicate, ownerValue = "e.artifact_id = $1", *owner.ArtifactID
	default:
		return nil, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	if len(options.ids) > 0 {
		exclude, arguments := options.excludeTypesCondition(ownerValue, options.ids)
		return s.readEventRows(ctx, who, eventSelect+`
			where `+predicate+` and e.id = any($2)`+exclude+`
			order by e.seq asc
		`, arguments...)
	}
	if options.descending {
		if options.hasBefore {
			exclude, arguments := options.excludeTypesCondition(ownerValue, options.before, options.limit)
			return s.readEventRows(ctx, who, eventSelect+`
				where `+predicate+` and e.seq < $2`+exclude+`
				order by e.seq desc limit $3
			`, arguments...)
		}
		exclude, arguments := options.excludeTypesCondition(ownerValue, options.limit)
		return s.readEventRows(ctx, who, eventSelect+`
			where `+predicate+exclude+`
			order by e.seq desc limit $2
		`, arguments...)
	}
	exclude, arguments := options.excludeTypesCondition(ownerValue, options.after, options.limit)
	return s.readEventRows(ctx, who, eventSelect+`
		where `+predicate+` and e.seq > $2`+exclude+`
		order by e.seq asc limit $3
	`, arguments...)
}

// readEventsAfterID reads one page of the global event log in id order: at most limit of the
// events whose ids are in (after, through]. Ids are not commit order, so a reader that moves its
// cursor to a page's last row passes a through at or below the safe horizon (events.Horizon),
// where every event is final: no lower id the page skipped can commit later.
func (s *server) readEventsAfterID(ctx context.Context, who model.Actor, after, through int64, limit int) ([]model.Event, error) {
	return s.readEventRows(ctx, who, eventSelect+`
		where e.id > $1 and e.id <= $2
		order by e.id asc limit $3
	`, after, through, limit)
}

// heldEventColumns are eventSelect's columns over heldEventJoins: the project they answer is
// eventSelect's, which only the event's own document gives.
const heldEventColumns = `e.id, e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, case when e.artifact_id is not null then ar.project_key end, ''), e.seq, e.type, e.actor, e.notify, e.created_at, e.payload`

// heldEventJoins are the rows the event log's cheap pass reads an event e through: its issue i and
// its document ar, which is the event's own or, for a published reference, the document the
// reference publishes. A payload names a document or a message by its id as text, which reads the
// table's primary key only as a uuid (store.CanonicalUUID: a value of any other spelling, which no
// id's text equals, names no row).
var heldEventJoins = `
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = coalesce(e.artifact_id, case when e.type = 'references.published' then ` +
	store.CanonicalUUID("(e.payload->>'artifact_id')") + ` end)`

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
		when e.artifact_id is not null or e.type = 'references.published' then ar.id is not null and ` +
		access.DocumentClauseOver("ar", "true", "$3") + `
		when e.type like 'message.%' then true
		else ` + access.OpenClause("$3") + `
	end)`
	eventLogPassJudged = `(case
		when e.issue_key is not null or e.project_key is not null then true
		when e.artifact_id is not null or e.type = 'references.published' then ar.id is null or ` +
		access.DocumentClauseOver("ar", "true", "$3") + ` = ` + access.DocumentClauseOver("ar", "false", "$3") + `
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
// of each, then whether the pass decided it.
func (page eventLogPage) pass(columns string, after int64, before *int64, viewer []byte, limit int) (string, []any) {
	arguments := []any{after, page.through, viewer, limit}
	statement := `select ` + columns + `, ` + eventLogPassJudged + `
		from events e` + heldEventJoins + `
		where e.id > $1 and e.id <= $2 and ` + eventLogPassClause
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
		sees, err := s.judgeUndecided(ctx, read, seen)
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
		read, judged, err := s.scanEventRows(ctx, statement, true, arguments...)
		if err != nil {
			return nil, err
		}
		passed := make([]passedEvent, len(read))
		for index, event := range read {
			passed[index] = passedEvent{ID: event.ID, Judged: judged[index]}
		}
		sees, err := s.judgeUndecided(ctx, passed, seen)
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

// judgeUndecided judges, by eventLogJudgment for the viewer bound as viewer, the events of read the
// cheap pass left undecided, and answers whether viewer sees an event of read.
func (s *server) judgeUndecided(ctx context.Context, read []passedEvent, viewer []byte) (func(passedEvent) bool, error) {
	var undecided []int64
	for _, event := range read {
		if !event.Judged {
			undecided = append(undecided, event.ID)
		}
	}
	visible := map[int64]bool{}
	if len(undecided) > 0 {
		rows, err := s.deps.Store.Pool.Query(ctx, eventLogJudgment, undecided, viewer)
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

// readEventsAfterIDOnLog is readEventsAfterID for a reader whose cursor after is the id of an event
// it read with created_at afterAt (0 and the zero time before the first): the page holds rows only
// while that row still carries that created_at, in the statement's own snapshot. A reset of the log
// (e2e/reset.ts's delete with the table's sequence restarted, or `truncate events restart
// identity`) holds an ACCESS EXCLUSIVE lock on events until it commits, and the statement holds its
// ACCESS SHARE lock until it ends, so the reset lands wholly before or wholly after this read. A
// page read after a reset is therefore empty, never a page of the new log above the old cursor,
// which the reader would take for the events after the ones it read (events.EventLogWasReset
// tells the two cases apart).
func (s *server) readEventsAfterIDOnLog(ctx context.Context, who model.Actor, after int64, afterAt time.Time, through int64, limit int) ([]model.Event, error) {
	return s.readEventRows(ctx, who, eventSelect+`
		where e.id > $1 and e.id <= $2
		  and ($1 = 0 or exists (select 1 from events c where c.id = $1 and c.created_at = $4))
		order by e.id asc limit $3
	`, after, through, limit, afterAt)
}

// eventLogUnbrokenThrough is the id before the first one missing from the event log counted up
// from 1, or its newest id when none is missing: every id at or below it is a committed event.
// It reads the whole log, so feedEvents asks it only of a log that was reset beneath the relay,
// whose ids restart at 1 (`truncate events restart identity`) and which is as short as the time
// since that reset.
func (s *server) eventLogUnbrokenThrough(ctx context.Context) (int64, error) {
	var through int64
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(
			(select min(n) - 1 from (select id, row_number() over (order by id) as n from events) numbered where id <> n),
			(select max(id) from events),
			0)
	`).Scan(&through)
	return through, err
}

// eventFeedHeadWait bounds how long eventFeedHead waits on a process that has proven no horizon
// yet, while no mark it keeps counts (an event insert of this database open since before every
// mark), measured on the server's poll clock (Deps.PollClock). It waits nowhere else.
//
// While it waits it marks again after each wait of eventFeedHeadBackoff: eventFeedHeadFirstWait,
// doubling up to eventFeedHeadLongestWait. eventFeedHeadFirstWait is how soon a whoami held by an
// insert that ends at once marks again, so such a hold costs it about 10 ms;
// eventFeedHeadLongestWait bounds what a held whoami costs the database, one mark and the reads
// that judge it every 250 ms until the insert ends or eventFeedHeadWait has passed, and how late
// past the insert's end it answers.
const (
	eventFeedHeadWait        = 2 * time.Second
	eventFeedHeadFirstWait   = 10 * time.Millisecond
	eventFeedHeadLongestWait = 250 * time.Millisecond
)

// eventFeedHeadBackoff is eventFeedHead's schedule of waits between its marks, read by the wait it
// last used (Next).
var eventFeedHeadBackoff = retry.Backoff{Base: eventFeedHeadFirstWait, Cap: eventFeedHeadLongestWait}

// ErrEventHeadUnproven is eventFeedHead's answer when it has no id it can vouch for: GET
// /auth/whoami answers it, and only it, 503 EVENT_HEAD_UNAVAILABLE, which the page asks again for
// as long as it lasts. A failed read of the database or the horizon's pool is another error, which
// whoami answers 503 EVENT_HEAD_READ_FAILED and the page retries on its bounded rule.
var ErrEventHeadUnproven = errors.New("no event id is proven final yet: an event insert has been open since before every mark")

// eventFeedHead is the event_head GET /auth/whoami answers, which a page resumes its first events
// subscription from: an id at or below which every event is final, so a page that starts its reads
// after it and is replayed every event above it misses nothing that commits later.
//
// It answers at once (server.writerFloor): the newest of the server's marks that counts, a mark
// older than every transaction that holds a write lock on events, or the horizon already proven
// here or persisted by any process when none counts. A mark taken a moment ago counts as soon as the event
// writes open then have ended, which for this service's own writes is milliseconds, so the head
// trails the log's newest id by about that. A transaction that holds a transaction id and has
// inserted no event, here or in another database, keeps nothing waiting.
//
// It never answers 0 for a log it cannot vouch for: a process with no mark counting and no horizon
// proven or persisted (a first boot, a reset log) would send its page to replay the whole log. That
// one waits, eventFeedHeadWait at most, marking again after each wait of eventFeedHeadBackoff, and
// past it answers ErrEventHeadUnproven, which is logged and which the page asks again for. The
// waits and their bound run on the server's poll clock (Deps.PollClock).
func (s *server) eventFeedHead(ctx context.Context) (int64, error) {
	floor, ok, _, err := s.writerFloor(ctx)
	if err != nil || ok || floor > 0 {
		return floor, err
	}
	polls := s.pollClock()
	deadline := polls.Now().Add(eventFeedHeadWait)
	for wait := eventFeedHeadBackoff.Next(0); polls.Now().Before(deadline); wait = eventFeedHeadBackoff.Next(wait) {
		if err := polls.Sleep(ctx, wait); err != nil {
			return 0, err
		}
		if floor, ok, _, err = s.writerFloor(ctx); err != nil || ok || floor > 0 {
			return floor, err
		}
	}
	slog.Warn("dispatch: whoami has no event_head to answer: no horizon is proven yet and an event insert of this database has been open since before every mark", "wait", eventFeedHeadWait)
	return 0, ErrEventHeadUnproven
}

func (s *server) readEventRows(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
	events, _, err := s.scanEventRows(ctx, query, false, arguments...)
	if err != nil {
		return nil, err
	}
	if err := s.attachEventFields(ctx, who, events); err != nil {
		return nil, err
	}
	return events, nil
}

// scanEventRows reads the rows of query, eventSelect's columns and, where judged is set, a boolean
// after them, which it answers in row order.
func (s *server) scanEventRows(ctx context.Context, query string, judged bool, arguments ...any) ([]model.Event, []bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, query, arguments...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	// The loop only copies each row out, and the actors are decoded once the rows are read: pgx
	// holds the statement, and the pooled connection under it, until the last row is read, so
	// work done inside the loop keeps the connection from the pool and counts as database time
	// (store.requestTimer). A replay reads up to maxLiveReplay rows here.
	events := []model.Event{}
	actors := [][]byte{}
	var judgments []bool
	var event model.Event
	var actor, payload []byte
	var decided bool
	destinations := []any{&event.ID, &event.IssueKey, &event.ArtifactID, &event.Project, &event.Seq, &event.Type, &actor, &event.Notify,
		&event.CreatedAt, &payload}
	if judged {
		destinations = append(destinations, &decided)
	}
	for rows.Next() {
		event, actor, payload = model.Event{}, nil, nil
		if err := rows.Scan(destinations...); err != nil {
			return nil, nil, err
		}
		event.Payload = json.RawMessage(payload)
		events = append(events, event)
		actors = append(actors, actor)
		if judged {
			judgments = append(judgments, decided)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for index, actor := range actors {
		if err := json.Unmarshal(actor, &events[index].Actor); err != nil {
			return nil, nil, fmt.Errorf("decode event actor: %w", err)
		}
	}
	return events, judgments, nil
}

// attachEventFields adds to events what a read of the log adds from rows elsewhere: an ask's
// fields (attachAskEventFields) and a post's marks (attachPostMarks).
func (s *server) attachEventFields(ctx context.Context, who model.Actor, events []model.Event) error {
	if err := s.attachAskEventFields(ctx, who, events); err != nil {
		return err
	}
	return s.attachPostMarks(ctx, events)
}

// askEventKinds are the kinds of event whose payload is an ask, to which a read adds the ask's
// fields (attachAskEventFields): the types the asks shadow reads an ask's state from.
var askEventKinds = func() map[string]bool {
	kinds := map[string]bool{}
	for _, kind := range asof.AskStateTypes() {
		kinds[kind] = true
	}
	return kinds
}()

// postBodyEventKinds is the kind of post each event kind's payload is about: the kind whose
// table the payload's `id` names, and whose own body the payload carries under `body`. They are
// what attachPostMarks marks: every other kind of either post carries no body of its own.
// Receipts carry no text of the post (comment.delivery, message.delivery, message.accepted and
// message.withdrawn). The message receipts name the message under message_id. A delete event
// (comment.deleted, message.deleted) is built from the post with its body cleared and carries no
// text of the post a reply answers either (deleteEventReplyBlock). The other events of a reply
// also carry the text of the post it answers, which the event log keeps (reply_body and
// reply_block.text, below).
var postBodyEventKinds = map[string]refs.ItemKind{
	"comment.created":          refs.ItemComment,
	"comment.edited":           refs.ItemComment,
	"comment.answered":         refs.ItemComment,
	"comment.resolved":         refs.ItemComment,
	"comment.reopened":         refs.ItemComment,
	"comment.anchor_refreshed": refs.ItemComment,
	// The two suggestion kinds are a comment's own events under another name
	// (comment_actions.go, commentAction).
	"suggestion.accepted": refs.ItemComment,
	"suggestion.rejected": refs.ItemComment,
	"message.created":     refs.ItemMessage,
	"message.edited":      refs.ItemMessage,
	"message.answered":    refs.ItemMessage,
}

// postMarks are the marks a post's author left on it since it was written, as the post itself
// reads with them: when they last replaced its body (comments.edited_at, messages.edited_at), nil
// on a post nobody edited, and when they deleted it and who they are (deleted_at, deleted_by), as
// model.DeletedPostMark reads every other read's copy of that mark. deletedBy is nil where the
// row records no actor, which is the mark an event payload then carries as a null deleted_by.
// quoteCleared is that the comment's stored anchor quote is empty. Only the delete of a comment
// whose insert suggestion no accept made document text, pending or rejected, empties a quote, and
// only its own (clearDeletedPostBody), since that quote is the text the suggestion inserted. No
// other write stores an empty quote - an anchor's quote is refused empty (resolveAnchor) and every
// mark a refresh reads it from covers text. A message carries no anchor, so it is false there.
type postMarks struct {
	editedAt     *time.Time
	deletedAt    *time.Time
	deletedBy    *model.Actor
	quoteCleared bool
}

// postKey names one post an event page holds: the kind of post it is, which names the table its
// id is in (refs.ItemKind.ItemTable), and the id. Each kind's ids are its own, so a comment and a
// message of the same id are two posts here.
type postKey struct {
	kind refs.ItemKind
	id   string
}

// attachPostMarks gives every event of an edited or a deleted comment or message the marks the
// post itself reads with. Of an edited post it sets edited_at to the time its author last
// replaced the body: an event keeps the edited_at of the moment it was written, null on the
// post's creation, beside the body as it stood then, so without the post's own mark a read of
// the log would print that body as if nobody had replaced it since. Of a deleted post it also
// takes the body out of the payload: a read of the post's own events says that it is deleted and
// gives no part of what it said, the anchor quote of a deleted comment's insert suggestion
// included, while the events of a reply that quote it keep the preview they froze of it (below).
// The stored row is never rewritten - the log is the record of what happened - so the marks are
// read here, at every read, which is why readEventRows calls it for readEvents and
// readEventsAfterID alike. The time of each edit stays the created_at of the edit's own event.
//
// It is this file's own way of filling what a payload cannot carry from the write that appended
// it (attachAskEventFields): the events table holds no comment id and no message id, so there is
// nothing for eventSelect to join on, and a column joined onto the row could not remove the
// payload's body anyway.
//
// The frozen previews of another post stay, as the delete leaves them: the reply_body and the
// reply_block.text of a message reply's message.answered and of its message.edited written
// before the delete, and the reply_block.text of a comment reply's comment.created or
// comment.answered and of each later event of that reply written before the delete but its
// comment.deleted. So do the reply_block.quote and reply_block.occurrence of those events, the
// words of the post the reply quotes. A reply's own delete event, message.deleted or
// comment.deleted, carries no text, quote or occurrence of the post it answers whenever it is
// written (deleteEventReplyBlock), and an event of the reply written after the delete carries none
// of them (refs.ReplyBlocks). Each is part of an event of the post that quoted it, and only the
// quoted post's own events are marked here. So are the document events of an accepted
// suggestion, which are no event of the post: the accept's artifact.version, and an
// artifact.renamed written before the delete, which carries every version, keep the name the
// accept gave the version.
func (s *server) attachPostMarks(ctx context.Context, events []model.Event) error {
	// The ids the page names, by the kind of post each is an id of; that kind names the table
	// readPostMarks reads it in.
	ids := map[refs.ItemKind][]string{}
	// What the first pass found for each event, which the second reads rather than finding
	// again: the post the payload names, and the payload it was read from. A raw payload is
	// nil for every event this read leaves alone.
	keys := make([]postKey, len(events))
	raws := make([]json.RawMessage, len(events))
	// A page holds several events of one post - its creation, its edit, its delete - and the
	// read asks after each post once.
	asked := map[postKey]bool{}
	for index := range events {
		kind, carriesBody := postBodyEventKinds[events[index].Type]
		if !carriesBody {
			continue
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("decode %s payload: expected raw JSON", events[index].Type)
		}
		// A payload this server did not write - an older build's, a test's - need name no post:
		// one that names none is passed through as the database returned it.
		var header struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &header); err != nil || header.ID == "" {
			continue
		}
		key := postKey{kind: kind, id: header.ID}
		keys[index], raws[index] = key, raw
		if asked[key] {
			continue
		}
		asked[key] = true
		ids[kind] = append(ids[kind], header.ID)
	}
	marks, err := s.readPostMarks(ctx, ids)
	if err != nil {
		return err
	}
	if len(marks) == 0 {
		return nil
	}
	for index := range events {
		if raws[index] == nil {
			continue
		}
		// Each kind's id names its own table, so a comment event reads the comments' marks and
		// a message event the messages', which is what the key the first pass built says.
		post, found := marks[keys[index]]
		if !found {
			continue
		}
		payload := map[string]any{}
		if err := json.Unmarshal(raws[index], &payload); err != nil {
			return fmt.Errorf("decode %s payload: %w", events[index].Type, err)
		}
		if post.editedAt != nil {
			payload["edited_at"] = post.editedAt
		}
		if post.deletedAt != nil {
			// The body, the mark that it was cut short, and a suggestion's replacement text,
			// which is the comment's text too and which the delete clears with the body.
			delete(payload, "body")
			delete(payload, "body_truncated")
			delete(payload, "suggestion")
			// The quote the row holds empty, which every event the comment wrote before its delete
			// carries in its anchor as it stood then. A quote is document text and stays - an
			// accepted insert's, a replace's, a delete's and a plain comment's - but for one: the
			// text an insert suggestion put in the document and no accept made document text, which
			// the comment's own delete emptied with the body.
			if anchor, ok := payload["anchor"].(map[string]any); ok && post.quoteCleared {
				anchor["quote"] = ""
			}
			payload["deleted_at"] = post.deletedAt
			payload["deleted_by"] = post.deletedBy
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode %s payload: %w", events[index].Type, err)
		}
		events[index].Payload = json.RawMessage(encoded)
	}
	return nil
}

// readPostMarks reads the marks of each post of ids that is edited or deleted, in one statement
// over the table of each kind that has an id to read: the table refs names for the kind, which
// owns the map of an item kind to its storage (refs.ItemKind.ItemTable), as postHistoryOwner
// reads it, with whether a comment's stored anchor quote is empty (postMarks.quoteCleared). Each
// id is matched as text, through the comments_id_text and messages_id_text indexes, so a payload
// id that is not a uuid cannot fail the read, as it would under a cast of the parameter. Each row
// names the kind it came from, which the id alone does not say.
func (s *server) readPostMarks(ctx context.Context, ids map[refs.ItemKind][]string) (map[postKey]postMarks, error) {
	marks := map[postKey]postMarks{}
	// One select per kind that has an id to read, in a fixed order rather than a map's, each
	// with the parameter its ids are passed as.
	selects, arguments := []string{}, []any{}
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage} {
		if len(ids[kind]) == 0 {
			continue
		}
		items, _, err := kind.ItemTable()
		if err != nil {
			return nil, err
		}
		quoteCleared := "false"
		if kind == refs.ItemComment {
			quoteCleared = "coalesce(anchor->>'quote' = '', false)"
		}
		arguments = append(arguments, ids[kind])
		selects = append(selects, fmt.Sprintf(`
		select '%s'::text, id::text, edited_at, deleted_at, deleted_by, %s from %s
		where id::text = any($%d::text[]) and (edited_at is not null or deleted_at is not null)`, kind, quoteCleared, items, len(arguments)))
	}
	if len(selects) == 0 {
		return marks, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, strings.Join(selects, "\n\t\tunion all"), arguments...)
	if err != nil {
		return nil, fmt.Errorf("read the corrected posts of an event page: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key postKey
		var kind string
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		var quoteCleared bool
		if err := rows.Scan(&kind, &key.id, &editedAt, &deletedAt, &deletedBy, &quoteCleared); err != nil {
			return nil, fmt.Errorf("read the corrected posts of an event page: %w", err)
		}
		key.kind = refs.ItemKind(kind)
		mark := postMarks{editedAt: editedAt, quoteCleared: quoteCleared}
		var err error
		if mark.deletedAt, mark.deletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return nil, fmt.Errorf("post %s: %w", key.id, err)
		}
		marks[key] = mark
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the corrected posts of an event page: %w", err)
	}
	return marks, nil
}

// decodedAskEventPayload is the ask payload that needs read-time fields added before it is written
// to an event response. Other event payloads remain their database JSON.
type decodedAskEventPayload struct {
	event   *model.Event
	payload map[string]any
}

// attachAskEventFields fills the ask fields an event payload cannot carry from the write that
// appended it: the id of the event that opened the ask, its inbound backlink count, the part ids
// of the options and answer it shows with the ask's part revision, and its anchor document. Each
// is the ask's fact now, not the write's. Ask payloads are decoded because those fields are
// added, and an ask.answered payload's selected lists are read as model.AskAnswer reads them
// (normalizeAnsweredSelected); every other payload passes through as the database returned it.
func (s *server) attachAskEventFields(ctx context.Context, who model.Actor, events []model.Event) error {
	asks := []model.Ask{}
	payloads := []decodedAskEventPayload{}
	for index := range events {
		if !askEventKinds[events[index].Type] {
			continue
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("decode %s payload: expected raw JSON", events[index].Type)
		}
		payload := map[string]any{}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return fmt.Errorf("decode %s payload: %w", events[index].Type, err)
		}
		if events[index].Type == "ask.answered" {
			if err := normalizeAnsweredSelected(raw, payload); err != nil {
				return err
			}
		}
		askID, ok := payload["id"].(string)
		if !ok || askID == "" {
			return fmt.Errorf("decode %s payload: ask id missing", events[index].Type)
		}
		shell, err := askEventShell(askID, raw)
		if err != nil {
			return err
		}
		asks = append(asks, shell)
		payloads = append(payloads, decodedAskEventPayload{event: &events[index], payload: payload})
	}
	askPointers := make([]*model.Ask, len(asks))
	for index := range asks {
		askPointers[index] = &asks[index]
	}
	if err := loadAskDetails(ctx, s.deps.Store.Pool, who, askPointers); err != nil {
		return err
	}
	for index := range payloads {
		payloads[index].payload["opened_event_id"] = *asks[index].OpenedEventID
		// A read at a cut reads no count (queueAskDetails): the payload then carries none.
		if count := asks[index].ReferencedByCount; count != nil {
			payloads[index].payload[model.ReferencedByCountKey] = *count
		}
		attachAskEventPartIDs(payloads[index].payload, asks[index])
	}
	if err := s.attachAskDocumentArtifacts(ctx, payloads); err != nil {
		return err
	}
	for _, payload := range payloads {
		encoded, err := json.Marshal(payload.payload)
		if err != nil {
			return fmt.Errorf("encode %s payload: %w", payload.event.Type, err)
		}
		payload.event.Payload = json.RawMessage(encoded)
	}
	return nil
}

// askEventShell is the ask refs.QueueAskPartIDs matches the stored parts against: its id and the
// options and the answer this payload itself carries, as the write recorded them. Their text is
// what identifies a part, so a payload the ask has moved past - an ask.opened whose options an
// edit has since replaced, an ask.answered superseded by another answer - matches no part of the
// ask now and carries no id. The payload's own fields are never rewritten from the ask's row;
// only the ids attachAskEventPartIDs writes are added.
func askEventShell(askID string, raw json.RawMessage) (model.Ask, error) {
	var shell struct {
		Options []model.AskOption `json:"options"`
		Answer  *model.AskAnswer  `json:"answer"`
	}
	if err := json.Unmarshal(raw, &shell); err != nil {
		return model.Ask{}, fmt.Errorf("decode the options and answer of ask %s: %w", askID, err)
	}
	return model.Ask{ID: askID, Options: shell.Options, Answer: shell.Answer}, nil
}

// attachAskEventPartIDs writes the part ids refs.QueueAskPartIDs read onto the payload's own options
// and answer, with the ask's part revision beside them, so a payload names each option it shows
// as every other read of the ask names it. An option or an answer no part of the ask stands for
// now - an ask.opened of an ask whose options an edit has since replaced, a superseded answer -
// carries no id, and an ask whose parts are not indexed yet no revision either: that read
// filled neither.
func attachAskEventPartIDs(payload map[string]any, ask model.Ask) {
	if ask.Revision > 0 {
		payload["revision"] = ask.Revision
	}
	options, _ := payload["options"].([]any)
	for index, option := range options {
		entry, decoded := option.(map[string]any)
		if !decoded || ask.Options[index].ID == "" {
			continue
		}
		entry["id"] = ask.Options[index].ID
	}
	if ask.Answer == nil || ask.Answer.ID == "" {
		return
	}
	if answer, carried := payload["answer"].(map[string]any); carried {
		answer["id"] = ask.Answer.ID
	}
}

// normalizeAnsweredSelected writes model.AskAnswer's reading of selected into an ask.answered
// payload's answer and previous_answer: an ask.answered event written before answers stored an
// empty list holds null there, and a client reads the list's length. Every other field of either
// answer stays as the payload holds it, and an answer the payload does not carry stays absent.
func normalizeAnsweredSelected(raw json.RawMessage, payload map[string]any) error {
	var answers struct {
		Answer         *model.AskAnswer `json:"answer"`
		PreviousAnswer *model.AskAnswer `json:"previous_answer"`
	}
	if err := json.Unmarshal(raw, &answers); err != nil {
		return fmt.Errorf("decode ask.answered answers: %w", err)
	}
	setSelected := func(key string, answer *model.AskAnswer) {
		if fields, ok := payload[key].(map[string]any); ok && answer != nil {
			fields["selected"] = answer.Selected
		}
	}
	setSelected("answer", answers.Answer)
	setSelected("previous_answer", answers.PreviousAnswer)
	return nil
}

// attachAskDocumentArtifacts hydrates anchor_artifact and approval_artifact on every ask event
// payload that names one, the same live lookup ask_rows.go's scanAskRow does for a read: an
// anchored ask's quoted document, or an approval request's document, both resolved by their
// current slug and primary flag rather than a value frozen at write time.
func (s *server) attachAskDocumentArtifacts(ctx context.Context, eventPayloads []decodedAskEventPayload) error {
	payloads := map[string][]decodedAskEventPayload{}
	for _, eventPayload := range eventPayloads {
		payload := eventPayload.payload
		_, hasAnchor := payload["anchor"].(map[string]any)
		_, hasApproval := payload["approval"].(map[string]any)
		if !hasAnchor && !hasApproval {
			if payload["anchor"] != nil {
				return fmt.Errorf("decode %s payload: anchor must be an object", eventPayload.event.Type)
			}
			continue
		}
		askID, ok := payload["id"].(string)
		if !ok || askID == "" {
			return fmt.Errorf("decode %s payload: ask id missing", eventPayload.event.Type)
		}
		payloads[askID] = append(payloads[askID], eventPayload)
	}
	if len(payloads) == 0 {
		return nil
	}
	askIDs := make([]string, 0, len(payloads))
	for askID := range payloads {
		askIDs = append(askIDs, askID)
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select a.id::text, aa.project_key, aa.slug, aa.name, aa.is_primary,
			pa.project_key, pa.slug, pa.name, pa.is_primary
		from asks a
		left join artifacts aa on aa.id = `+store.CastableUUID(`a.anchor->>'artifact_id'`)+`
		left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid
		where a.id::text = any($1)
	`, askIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	anchorArtifacts := make(map[string]model.AskAnchorArtifact, len(payloads))
	approvalArtifacts := make(map[string]model.AskAnchorArtifact, len(payloads))
	for rows.Next() {
		var askID string
		var anchor, approval nullableAskArtifactRef
		if err := rows.Scan(
			&askID,
			&anchor.project, &anchor.slug, &anchor.name, &anchor.primary,
			&approval.project, &approval.slug, &approval.name, &approval.primary,
		); err != nil {
			return err
		}
		if artifact := anchor.artifact(); artifact != nil {
			anchorArtifacts[askID] = *artifact
		}
		if artifact := approval.artifact(); artifact != nil {
			approvalArtifacts[askID] = *artifact
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for askID, asks := range payloads {
		anchorArtifact, anchorFound := anchorArtifacts[askID]
		approvalArtifact, approvalFound := approvalArtifacts[askID]
		for _, ask := range asks {
			delete(ask.payload, "anchor_artifact")
			delete(ask.payload, "approval_artifact")
			if anchorFound {
				ask.payload["anchor_artifact"] = anchorArtifact
			}
			if approvalFound {
				ask.payload["approval_artifact"] = approvalArtifact
			}
		}
	}
	return nil
}

// namedRow is the kind of row an event names besides the event's own owner, which
// leaveOutHiddenNames reads: an issue by its key, an ask, a document, a session or a message by its
// id, a role by its name, a person by their login and a project by its key.
type namedRow int

const (
	namedIssueKey namedRow = iota
	namedAskID
	namedDocumentID
	namedSession
	namedRole
	namedPerson
	namedProject
	namedMessage
)

// rowNames is a set of names of each kind of row (namedRow).
type rowNames [8]map[string]bool

func newRowNames() rowNames {
	var names rowNames
	for kind := range names {
		names[kind] = map[string]bool{}
	}
	return names
}

// collect is the hides of a pass that only reads the names it is passed: it adds each one to names
// and hides none. It adds a person's login only where persons is set: access.PersonClause passes
// every person to an open viewer, so only a viewer that is not open has a person to read.
func (names rowNames) collect(persons bool) func(kind namedRow, name string) bool {
	return func(kind namedRow, name string) bool {
		if kind != namedPerson || persons {
			names[kind][name] = true
		}
		return false
	}
}

func (names rowNames) hides(kind namedRow, name string) bool { return names[kind][name] }

func (names rowNames) empty() bool {
	return !slices.ContainsFunc(names[:], func(kind map[string]bool) bool { return len(kind) > 0 })
}

// eventIssueKeyFields are the payload fields whose value is one issue's key: an issue's parent and
// the issue its resolved priority comes from (model.Issue), a child's key on its parent's child.*
// events, the issues a pull request left and reached (issue.pull_request_attribution_changed), and
// the issue a check result was recorded on (result.*, which is appended on the check's own issue,
// so its check_issue, check_artifact_id and check_block_id are the event's own). A field of one of
// these names in another payload holds no issue's key, and so names no issue that could hide.
var eventIssueKeyFields = []string{"parent", "priority_from", "child_key", "from", "to", "issue"}

// eventIssueKeyListFields are the payload fields whose value is a list of issues' keys: an issue's
// blocked_by and needs, and its parent chain (ancestors).
var eventIssueKeyListFields = []string{"blocked_by", "needs", "ancestors"}

// eventPersonFields are the payload fields whose value is one person's login: an issue's and a
// project's assignee, whom an ask waits on and who handed it there (model.Ask), who gave an answer
// (model.AskAnswer), and whose mark user_state.updated, user_thread_state.updated and
// user_agent_state.updated record (login).
var eventPersonFields = []string{"assignee", "asked_of", "asked_of_by", "user", "login"}

// eventPersonListFields are the payload fields whose value is a list of logins: the people whose
// Inbox a write moves (thread_logins) and a document's human editors (artifact.human_edited).
var eventPersonListFields = []string{"thread_logins", "editors"}

// eventNamingKeys are the keys of every payload field leaveOutNames reads of an issue, an ask, a
// document or a message (an ask rewrite's question_message), as both spellings of a payload write
// a key (the database's and encoding/json's): its name in quotes and the colon.
var eventNamingKeys = func() [][]byte {
	fields := slices.Concat(eventIssueKeyFields, eventIssueKeyListFields,
		[]string{"forced", model.ReferencesChangedKey, "anchor", "scope_artifact_id", "question_message"})
	keys := make([][]byte, len(fields))
	for index, field := range fields {
		keys[index] = []byte(`"` + field + `":`)
	}
	return keys
}()

// eventNameMarks are the words every name of a session, a role or a project leaveOutWho reads
// holds, in its field's name or in its value (an actor's kind, a route's session: or role:,
// role.undelivered's role, a project field's name), and eventPersonMarks those every person's login
// holds: a person actor's kind, which is all a payload like artifact.approved's holds of its
// reviewer, or the name of its field, each in quotes. A payload that holds no key of
// eventNamingKeys and none of these names no row a read could leave out, and is not decoded
// (payloadMayNameRows).
var (
	eventNameMarks   = [][]byte{[]byte("session"), []byte("role"), []byte("project")}
	eventPersonMarks = func() [][]byte {
		marks := [][]byte{[]byte(`"user"`)}
		for _, field := range slices.Concat(eventPersonFields, eventPersonListFields) {
			if mark := []byte(`"` + field + `"`); !slices.ContainsFunc(marks, func(held []byte) bool { return bytes.Equal(held, mark) }) {
				marks = append(marks, mark)
			}
		}
		return marks
	}()
)

func payloadMayNameRows(raw json.RawMessage, persons bool) bool {
	holds := func(marks [][]byte) bool {
		return slices.ContainsFunc(marks, func(mark []byte) bool { return bytes.Contains(raw, mark) })
	}
	return holds(eventNamingKeys) || holds(eventNameMarks) || persons && holds(eventPersonMarks)
}

// hiddenNodesStatement is which of the asks ($1), the documents ($2), the sessions ($4), the roles
// ($5), the people ($6), the projects ($7) and the messages ($8), each named by its id, its name,
// its login or its key as text, the viewer bound at $3 does not see: an ask by the issue or the
// document that owns it (access.OwnedRowClause over the owner it joins, ItemOwnerClause's rule), a
// document by its project or its conversation (access.DocumentClause), a session by
// access.SessionClause, a role by access.RoleClause, a person by access.PersonClause, a project by
// access.ProjectClause and a message by access.MessageClause. An ask, a document, a project or a
// message no row holds is none of them; a session that neither a pair nor a listener record places
// is one while a project is private, since SessionClause then passes it to no viewer but its own.
// Each ask, document and message id is matched as text, through asks_id_text, artifacts_id_text and
// messages_id_text, so an id in a payload that is no uuid fails nothing. hiddenRowNames runs it
// with no cut, so a read at a cut reads each row as it stands now, as hiddenIssueKeys does.
var hiddenNodesStatement = `select 'ask', a.id::text from public.asks a
		left join public.issues ask_issue on ask_issue.key = a.issue_key
		left join public.artifacts ask_document on ask_document.id = a.artifact_id
		where a.id::text = any($1::text[]) and not ` +
	access.OwnedRowClause("coalesce(ask_issue.project_key, ask_document.project_key)", "ask_document.session_id", "$3") + `
	union all
	select 'document', d.id::text from public.artifacts d
		where d.id::text = any($2::text[]) and not ` + access.DocumentClause("d", "$3") + `
	union all
	select 'session', named_session.id from unnest($4::text[]) as named_session (id)
		where not ` + access.SessionClause("named_session.id", "$3") + `
	union all
	select 'role', named_role.name from unnest($5::text[]) as named_role (name)
		where not ` + access.RoleClause("named_role.name", "$3") + `
	union all
	select 'person', named_person.login from unnest($6::text[]) as named_person (login)
		where not ` + access.PersonClause("named_person.login", "$3") + `
	union all
	select 'project', named_project.key from public.projects named_project
		where named_project.key = any($7::text[]) and not ` + access.ProjectClause("named_project.key", "$3") + `
	union all
	select 'message', m.id::text from public.messages m
		where m.id::text = any($8::text[]) and not ` + access.MessageClause("m", "$3")

// leaveOutHiddenNames leaves out of each of events every name of a row viewer does not see, for a
// handler that holds its rows to viewer (heldViewer) and writes them through WriteJSON. An event
// the caller sees can name a row of a project it does not see: an issue's blocker, parent, child or
// ancestor, the issue a check result or a pull request was recorded on with the result, a node a
// write moved the references of (model.ChangedReference), or the document an ask or a comment
// anchors. It can also name a session (access.SessionClause), a role (access.RoleClause), a person
// (access.PersonClause), a project (access.ProjectClause) or a message (access.MessageClause) the
// caller may not see: as its own actor (leaveOutActor), or in its payload as an author, a target, a
// delivery's recipient, a role's holder, an assignee, a login whose Inbox the write moved, the
// project an actor's token names or the message an ask's rewrite asked its session in
// (leaveOutWho). Each such name is left out (leaveOutNames), and every other payload stays as the
// database returned it. Which rows hide is read as it stands now, at a cut too (hiddenIssueKeys),
// and a name of no row hides nothing. The project the event's own actor's token names is left to
// the writer pass WriteJSON's answers go through (holdWriters), which reads a model.Actor and no
// payload.
func (s *server) leaveOutHiddenNames(ctx context.Context, viewer model.Viewer, events []model.Event) error {
	_, err := s.leftOutHiddenNames(ctx, viewer, events, false)
	return err
}

// leftOutHiddenNames is leaveOutHiddenNames, answering every name it left out by its kind: what a
// held caller's validator of an issue's feed covers beside the page (heldFeedETag). Where
// asBytes is set it leaves out the project each event's own actor's token names too
// (leaveOutActorProject), for an answer written as bytes, which the writer pass does not read.
func (s *server) leftOutHiddenNames(ctx context.Context, viewer model.Viewer, events []model.Event, asBytes bool) (rowNames, error) {
	payloads := make([]map[string]any, len(events))
	named := newRowNames()
	collect := named.collect(!viewer.Open)
	// The project an event is of is one the caller sees, or the event would not be read, and
	// nearly every payload names it; reading it as a name would ask the database every time.
	var own string
	collectNamed := func(kind namedRow, name string) bool {
		return !(kind == namedProject && name == own) && collect(kind, name)
	}
	for index := range events {
		own = events[index].Project
		leaveOutActor(&events[index].Actor, collectNamed)
		if asBytes {
			leaveOutActorProject(&events[index].Actor, collectNamed)
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return rowNames{}, fmt.Errorf("decode %s payload: expected raw JSON", events[index].Type)
		}
		if !payloadMayNameRows(raw, !viewer.Open) {
			continue
		}
		// A number keeps the text it has, so a payload written again reads each one unchanged.
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&payloads[index]); err != nil {
			// A payload that is no object names no row this reads.
			payloads[index] = nil
			continue
		}
		leaveOutNames(events[index].Type, payloads[index], collectNamed)
	}
	hidden, err := s.hiddenRowNames(ctx, viewer, named)
	if err != nil || hidden.empty() {
		return hidden, err
	}
	for index, payload := range payloads {
		leaveOutActor(&events[index].Actor, hidden.hides)
		if asBytes {
			leaveOutActorProject(&events[index].Actor, hidden.hides)
		}
		if payload == nil || !leaveOutNames(events[index].Type, payload, hidden.hides) {
			continue
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return rowNames{}, fmt.Errorf("encode %s payload: %w", events[index].Type, err)
		}
		events[index].Payload = json.RawMessage(encoded)
	}
	return hidden, nil
}

// leaveOutHiddenActors leaves out of each of actors the session and the person viewer may not see,
// as leaveOutHiddenNames leaves them out of an event's own actor (leaveOutActor), and leaves the
// project an actor's token names to the writer pass, as there.
func (s *server) leaveOutHiddenActors(ctx context.Context, viewer model.Viewer, actors []*model.Actor) error {
	named := newRowNames()
	collect := named.collect(!viewer.Open)
	for _, actor := range actors {
		leaveOutActor(actor, collect)
	}
	hidden, err := s.hiddenRowNames(ctx, viewer, named)
	if err != nil {
		return err
	}
	for _, actor := range actors {
		leaveOutActor(actor, hidden.hides)
	}
	return nil
}

// hiddenRowNames is each of named that names a row viewer does not see: an issue by its project
// (hiddenIssueKeys), and an ask, a document, a session, a role, a person, a project and a message
// in one statement (hiddenNodesStatement), which runs only for names that hold one of those.
func (s *server) hiddenRowNames(ctx context.Context, viewer model.Viewer, named rowNames) (rowNames, error) {
	issues, err := hiddenIssueKeys(ctx, s.deps.Store.Pool, viewer, slices.Collect(maps.Keys(named[namedIssueKey])))
	if err != nil {
		return rowNames{}, err
	}
	hidden := newRowNames()
	hidden[namedIssueKey] = issues
	nodes := named
	nodes[namedIssueKey] = nil
	if nodes.empty() {
		return hidden, nil
	}
	list := func(kind namedRow) []string { return slices.Collect(maps.Keys(named[kind])) }
	rows, err := s.deps.Store.Pool.Query(asof.WithoutCut(ctx), hiddenNodesStatement, list(namedAskID), list(namedDocumentID),
		access.VisibilityArgument(viewer), list(namedSession), list(namedRole), list(namedPerson), list(namedProject),
		list(namedMessage))
	if err != nil {
		return rowNames{}, fmt.Errorf("read which named rows the caller does not see: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, name string
		if err := rows.Scan(&kind, &name); err != nil {
			return rowNames{}, fmt.Errorf("read which named rows the caller does not see: %w", err)
		}
		switch kind {
		case "ask":
			hidden[namedAskID][name] = true
		case "document":
			hidden[namedDocumentID][name] = true
		case "session":
			hidden[namedSession][name] = true
		case "role":
			hidden[namedRole][name] = true
		case "person":
			hidden[namedPerson][name] = true
		case "project":
			hidden[namedProject][name] = true
		default:
			hidden[namedMessage][name] = true
		}
	}
	return hidden, rows.Err()
}

// leaveOutNames passes hides each name payload holds of a row besides its event's own owner, every
// one of them, and leaves out each one hides answers true for. A field that holds one issue's key
// (eventIssueKeyFields) reads maskedField's value; a check result whose issue hides reads no
// result_id either, since the result is that issue's row, while the check's own ids stay; and an
// issue whose priority comes from a hidden issue reads no resolved_priority either, as every issue
// row answers it (keptPriority). A list of keys (eventIssueKeyListFields, a forced create's past)
// and references_changed keep every other entry. An anchor on a hidden document reads null, with
// no anchor_artifact, since its quote is that document's text, and an ask's scope_artifact_id,
// absent from a payload of no document, is left out. So is every name of a session, a role, a
// person, a project or a message, at any depth (leaveOutWho), and role.undelivered's role, the
// name of the role whose copy reached no session, reads "", as its type writes no null there. It
// reports whether it left out any.
func leaveOutNames(eventType string, payload map[string]any, hides func(kind namedRow, name string) bool) bool {
	names := func(kind namedRow, value any) bool {
		name, ok := value.(string)
		return ok && hides(kind, name)
	}
	left, resultHidden, priorityHidden := false, false, false
	for _, field := range eventIssueKeyFields {
		if names(namedIssueKey, payload[field]) {
			payload[field], left = maskedField(eventType, field), true
			resultHidden = resultHidden || field == "issue"
			priorityHidden = priorityHidden || field == "priority_from"
		}
	}
	if _, carried := payload["result_id"]; resultHidden && carried {
		payload["result_id"] = maskedField(eventType, "result_id")
	}
	if _, carried := payload["resolved_priority"]; priorityHidden && carried {
		payload["resolved_priority"] = nil
	}
	issueKey := func(value any) bool { return names(namedIssueKey, value) }
	for _, field := range eventIssueKeyListFields {
		if list, ok := payload[field].([]any); ok {
			if kept, dropped := withoutHiddenValues(list, issueKey); dropped {
				payload[field], left = kept, true
			}
		}
	}
	if forced, ok := payload["forced"].(map[string]any); ok {
		if past, ok := forced["past"].([]any); ok {
			if kept, dropped := withoutHiddenValues(past, issueKey); dropped {
				forced["past"], left = kept, true
			}
		}
	}
	if references, ok := payload[model.ReferencesChangedKey].([]any); ok {
		if kept, dropped := withoutHiddenValues(references, func(value any) bool { return changedReferenceHides(value, names) }); dropped {
			payload[model.ReferencesChangedKey], left = kept, true
		}
	}
	if anchor, ok := payload["anchor"].(map[string]any); ok && names(namedDocumentID, anchor["artifact_id"]) {
		payload["anchor"], left = nil, true
		delete(payload, "anchor_artifact")
	}
	if names(namedDocumentID, payload["scope_artifact_id"]) {
		delete(payload, "scope_artifact_id")
		left = true
	}
	if eventType == "role.undelivered" && names(namedRole, payload["role"]) {
		payload["role"], left = "", true
	}
	return leaveOutWho(eventType, payload, hides) || left
}

// changedReferenceHides reports whether the references_changed entry value names a row names
// answers true for: the node it is, by its kind (an issue by its key, an ask or a document by its
// id, a block by its document's artifact_id), or the issue or the document whose list holds an
// ask's row.
func changedReferenceHides(value any, names func(kind namedRow, value any) bool) bool {
	entry, ok := value.(map[string]any)
	if !ok {
		return false
	}
	hides := false
	switch entry["kind"] {
	case "issue":
		hides = names(namedIssueKey, entry["id"])
	case "ask":
		hides = names(namedAskID, entry["id"])
	case "artifact":
		hides = names(namedDocumentID, entry["id"])
	}
	// Each name is passed whatever the one before it answered, so a pass that reads the names of a
	// page meets every one of them.
	hides = names(namedIssueKey, entry["issue_key"]) || hides
	return names(namedDocumentID, entry["artifact_id"]) || hides
}

// withoutHiddenValues is values with each value hidden answers true for left out, and whether any
// was. It asks hidden of every value, and copies values only once one is left out.
func withoutHiddenValues(values []any, hidden func(any) bool) ([]any, bool) {
	var kept []any
	for index, value := range values {
		switch {
		case hidden(value):
			if kept == nil {
				kept = append(make([]any, 0, len(values)), values[:index]...)
			}
		case kept != nil:
			kept = append(kept, value)
		}
	}
	if kept == nil {
		return values, false
	}
	return kept, true
}

// leaveOutActor passes hides every name actor, an event's own, holds, and leaves out each one hides
// answers true for. A session or a person reads as an actor of its kind with no id: the shape a
// personal token's actor already has (personalTokenActor), where a null would not do, since an
// event's actor is never null. A session's owner is left out, and so is the session an act names,
// which then proves none.
func leaveOutActor(actor *model.Actor, hides func(kind namedRow, name string) bool) {
	switch {
	case actor.ID == "":
	case actor.Kind == "session" && hides(namedSession, actor.ID), actor.Kind == "user" && hides(namedPerson, actor.ID):
		*actor = model.Actor{Kind: actor.Kind}
		return
	}
	if actor.Owner != nil && *actor.Owner != "" && hides(namedPerson, *actor.Owner) {
		actor.Owner = nil
	}
	if actor.Act != nil && actor.Act.Session != "" && hides(namedSession, actor.Act.Session) {
		actor.Act.Session, actor.Act.SessionProven = "", false
	}
}

// leaveOutActorProject leaves out the project actor's token names (model.Actor.Project) where hides
// answers true for it, as the writer pass leaves it out of each model.Actor WriteJSON writes
// (holdWriters): for an answer written as bytes, which that pass does not read.
func leaveOutActorProject(actor *model.Actor, hides func(kind namedRow, name string) bool) {
	if actor.Project != nil && *actor.Project != "" && hides(namedProject, *actor.Project) {
		actor.Project = nil
	}
}

// leaveOutWho passes hides every name of a session, a role, a person, a project or a message object
// holds, at any depth, and leaves out each one hides answers true for. A field's name says what it
// names: an actor (kind session or user) by its id, a session actor by its owner too and an act by
// its session, a field whose name ends in session or session_id by a session's id, one whose name
// ends in route or target by a route (session:<id> or role:<name>), one of eventPersonFields by a
// login, one of eventProjectFields (an issue's, a document's, a comment's project_key) by a
// project's key, an ask rewrite's question_message by a message's id, and a list whose name ends in
// sessions or targets, or is one of eventPersonListFields, by ids, routes or logins. An actor is
// read the same wherever it sits, a field's value, a list's entry (a version's authors) or deeper:
// one whose id hides reads as its kind with no id where it is a field's value (leaveOutActor) and
// is left out where it is a list's entry, and every object reached is checked as an actor (kind
// session or user) for an owner, which only a session has, and for the project its token names, so
// a visible actor names no hidden person and no hidden project; each is left out, as the writer
// pass leaves the project out of a model.Actor, which no pass reads in a payload. The act's session
// is left out, and a field reads maskedField. A list leaves out each entry that names one
// (entryHides): an id, a route, a login, an actor, or a record of a session or a role, a delivery
// attempt, a mention, a follower or a role holder. An object whose own session_id or target names
// one is such a record as a whole, a receipt or a follow, so its title and its error, the
// listener's name for the session and its reason, which can spell the session's id or the role's
// name, read "" too, as their types write no null there. A message whose target names one keeps
// none of its deliveries: each is an attempt to that target, and a failed one's error spells it.
// It reports whether it left out any.
func leaveOutWho(eventType string, object map[string]any, hides func(kind namedRow, name string) bool) bool {
	left, record, targeted := false, false, false
	if owner, ok := object["owner"].(string); ok && owner != "" && object["kind"] == "session" && hides(namedPerson, owner) {
		delete(object, "owner")
		left = true
	}
	if project, ok := object["project"].(string); ok && project != "" && (object["kind"] == "session" || object["kind"] == "user") &&
		hides(namedProject, project) {
		delete(object, "project")
		left = true
	}
	for key, value := range object {
		switch value := value.(type) {
		case string:
			if fieldHides(key, value, hides) {
				object[key], left = maskedField(eventType, key), true
				record = record || key == "session_id" || key == "target"
				targeted = targeted || key == "target"
			}
		case map[string]any:
			switch {
			case actorHides(value, hides):
				object[key], left = map[string]any{"kind": value["kind"], "id": ""}, true
			case key == "act":
				if session, ok := value["session"].(string); ok && session != "" && hides(namedSession, session) {
					delete(value, "session")
					delete(value, "session_proven")
					left = true
				}
			default:
				left = leaveOutWho(eventType, value, hides) || left
			}
		case []any:
			kept, dropped := withoutHiddenValues(value, func(entry any) bool { return entryHides(key, entry, hides) })
			if dropped {
				object[key], left = kept, true
			}
			for _, entry := range kept {
				if entry, ok := entry.(map[string]any); ok {
					left = leaveOutWho(eventType, entry, hides) || left
				}
			}
		}
	}
	if record {
		for _, field := range [...]string{"title", "error"} {
			if _, carried := object[field]; carried {
				object[field] = ""
			}
		}
	}
	if _, carried := object["deliveries"].([]any); carried && targeted {
		object["deliveries"] = []any{}
	}
	return left
}

// maskedField is what a field of a payload of eventType reads once its name is left out
// (leaveOutNames, leaveOutWho), so that no reader's contract changes: null where the payload's
// written schema (packages/contracts/src) declares the field nullable, and "" where it declares a
// string that is never null, as an actor's id reads. Nullable: an issue's parent, priority_from,
// route and assignee, a project's default assignee, an ask's asked_of and asked_of_by, a message's
// target (messagePostEventTypes), comment.delivery's and a document's session_id,
// project.controller_changed's session and previous_session, and
// issue.pull_request_attribution_changed's from and to; and suppressed_route_session_id, which no
// written schema declares and Go writes as a pointer. Every other field this masks is a string:
// child.*'s child_key, result.*'s issue and result_id, a receipt's or a follow's session_id and
// target, a thread's target, a suppressed route, a project's key, a login, an answer's user and an
// ask rewrite's question_message.
func maskedField(eventType, key string) any {
	switch key {
	case "parent", "priority_from", "route", "assignee", "asked_of", "asked_of_by", "suppressed_route_session_id":
		return nil
	case "from", "to":
		if eventType == "issue.pull_request_attribution_changed" {
			return nil
		}
	case "session", "previous_session":
		if eventType == "project.controller_changed" {
			return nil
		}
	case "session_id":
		if eventType == "comment.delivery" || strings.HasPrefix(eventType, "artifact.") {
			return nil
		}
	case "target":
		if slices.Contains(messagePostEventTypes, eventType) {
			return nil
		}
	}
	return ""
}

// messagePostEventTypes are the events whose payload is the message itself (model.Message).
var messagePostEventTypes = []string{"message.created", "message.answered", "message.edited", "message.deleted"}

// eventProjectFields are the payload fields whose value is a project's key: an actor's, an issue's
// and a document's project, and a comment's project_key.
var eventProjectFields = []string{"project", "project_key"}

// fieldHides reports whether the field key, holding value, names a session, a role, a person, a
// project or a message hides answers true for, as leaveOutWho reads a field's name. An empty value
// names nothing.
func fieldHides(key, value string, hides func(kind namedRow, name string) bool) bool {
	switch {
	case value == "":
		return false
	case strings.HasSuffix(key, "session"), strings.HasSuffix(key, "session_id"):
		return hides(namedSession, value)
	case strings.HasSuffix(key, "route"), strings.HasSuffix(key, "target"):
		if id, ok := strings.CutPrefix(value, "session:"); ok {
			return id != "" && hides(namedSession, id)
		}
		name, ok := strings.CutPrefix(value, "role:")
		return ok && name != "" && hides(namedRole, name)
	case slices.Contains(eventPersonFields, key):
		return hides(namedPerson, value)
	case slices.Contains(eventProjectFields, key):
		return hides(namedProject, value)
	case key == "question_message":
		return hides(namedMessage, value)
	}
	return false
}

// entryHides reports whether entry, of the list named key, names a session, a role or a person
// hides answers true for: an id in a list whose name ends in sessions, a route in one whose name
// ends in targets, a login in one of eventPersonListFields, an actor that is one, or a record whose
// own session, session_id or target names one. It asks hides of each name the entry holds, whatever
// the one before it answered.
func entryHides(key string, entry any, hides func(kind namedRow, name string) bool) bool {
	switch entry := entry.(type) {
	case string:
		switch {
		case strings.HasSuffix(key, "sessions"):
			return fieldHides("session", entry, hides)
		case strings.HasSuffix(key, "targets"):
			return fieldHides("target", entry, hides)
		case slices.Contains(eventPersonListFields, key):
			return entry != "" && hides(namedPerson, entry)
		}
	case map[string]any:
		hidden := actorHides(entry, hides)
		for _, field := range [...]string{"session", "session_id", "target"} {
			if value, ok := entry[field].(string); ok {
				hidden = fieldHides(field, value, hides) || hidden
			}
		}
		return hidden
	}
	return false
}

// actorHides reports whether value is an actor, a session (kind session) or a person (kind user),
// that hides answers true for.
func actorHides(value map[string]any, hides func(kind namedRow, name string) bool) bool {
	id, ok := value["id"].(string)
	switch {
	case !ok || id == "":
		return false
	case value["kind"] == "session":
		return hides(namedSession, id)
	case value["kind"] == "user":
		return hides(namedPerson, id)
	}
	return false
}

func parseNonNegativeInt(raw, field string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, errorf(apicode.InvalidQuery, "%s must be a non-negative integer", field)
	}
	return value, nil
}

// parseEventPosition reads an event list's after or before, a position in its owner's event
// sequence: a non-negative integer that fits events.seq, an integer column (fitsIntegerColumn).
// Anything else names no event and is refused 400 INVALID_QUERY before any query is made with
// it. The whole log's after (listEventLog) is an event id, a bigint, and is read without this
// bound.
func parseEventPosition(raw, field string) (int64, error) {
	value, err := parseNonNegativeInt(raw, field)
	if err != nil || !fitsIntegerColumn(value) {
		return 0, errorf(apicode.InvalidQuery, "%s must be an integer from 0 to %d", field, maxIntegerColumn)
	}
	return value, nil
}

// parseEventLimit reads a page's limit: 1 to most, and most when absent.
func parseEventLimit(raw string, most int) (int, error) {
	if strings.TrimSpace(raw) == "" {
		return most, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > most {
		return 0, errorf(apicode.InvalidQuery, "limit must be between 1 and %d", most)
	}
	return limit, nil
}

func parseEventOrder(raw string) (bool, error) {
	switch strings.TrimSpace(raw) {
	case "", "asc":
		return false, nil
	case "desc":
		return true, nil
	default:
		return false, errorf(apicode.InvalidQuery, "order must be asc or desc")
	}
}

func parseEventIDs(raw string) ([]int64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 50 {
		return nil, errorf(apicode.InvalidQuery, "ids must include at most 50 values")
	}
	ids := make([]int64, len(parts))
	for index, part := range parts {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id < 1 {
			return nil, errorf(apicode.InvalidQuery, "ids must be positive integers")
		}
		ids[index] = id
	}
	return ids, nil
}

// parseEventExcludeTypes reads an event list's exclude_types: at most 50 comma-separated event
// types, each one Dispatch writes (contracts.DispatchEventTypes), which the page leaves out. A
// blank value leaves out none; an empty item or a type Dispatch does not write is refused 400
// INVALID_QUERY. The types come back sorted with no repeat, so every spelling of one set is read,
// and hashed into the feed's ETag, as the same list.
func parseEventExcludeTypes(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 50 {
		return nil, errorf(apicode.InvalidQuery, "exclude_types must include at most 50 values")
	}
	kinds := make([]string, len(parts))
	for index, part := range parts {
		kind := strings.TrimSpace(part)
		if kind == "" {
			return nil, errorf(apicode.InvalidQuery, "exclude_types must not hold an empty value")
		}
		// contracts.DispatchEventTypes is sorted, which a binary search needs.
		if _, known := slices.BinarySearch(contracts.DispatchEventTypes, kind); !known {
			return nil, errorf(apicode.InvalidQuery, "exclude_types must be event types Dispatch writes: %q is not one", kind)
		}
		kinds[index] = kind
	}
	slices.Sort(kinds)
	return slices.Compact(kinds), nil
}
