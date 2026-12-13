package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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
// Only a reader that sees every project takes either shortcut. Any other reader (sightBound) is
// shown a page that its sight decides beyond the issue's rows: each delivery to a session it does
// not see is masked (maskDeliveryEvents), and each ask's referenced_by_count leaves out the
// backlinks it may not see. That sight moves with no append to this feed, so such a reader's page
// is read whole on every request, under no validator of metadata and from no kept bytes, and goes
// out under a validator of its own bytes (writeSightBoundListAnswer).
//
// What the validator of metadata does not cover is the handful of fields an ask event's payload is
// given at read time from rows elsewhere (attachAskEventFields). The validator decides both
// answers this route gives: the 304 a reader holding the ETag is answered, and the kept bytes
// (listAnswers.answer) a reader who sends no validator at all is written, which is a fresh page
// load. So what follows is what either reader can be shown after it moved, and before this
// change a fresh load always read all of it current.
//
// Each field, and what moves it:
//
//   - referenced_by_count, the edges that point at the ask. An inbound backlink is counted on
//     the write that makes it, which is another issue's comment, message or document, and that
//     write moves that issue's sequence and no sequence of this one. It can be stale. The count
//     is also read as the reader (refs.QueueBacklinkCounts, which drops an edge whose source the
//     reader may not see), so two readers of one feed can be given two counts. Only a reader that
//     sees every project is answered from the validator or the kept bytes, and every such reader
//     is given one count, since every node Dispatch writes today is visible to everyone who may
//     read its project (refs/visibility.go); a node kind reserved for its author would have to be
//     named in the kept key.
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
	trees := wantsDisplayTrees(r)
	cut, atCut := asof.CutFrom(r.Context())
	bound := sightBound(r)
	var key listAnswerKey
	issueHeld := false
	if !atCut && !bound {
		lastSeq, createdAt, held, err := s.issueEventSequence(r.Context(), r.PathValue("key"))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		etag := s.eventFeedETag(lastSeq, createdAt, options, trees)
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
	if bound {
		s.writeSightBoundListAnswer(w, r, encoded, trees)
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
// one's (packages/dispatch/e2e/seed.ts) - and it is the reading a restored database gives a
// process that outlived the restore. So the row's birth stamp is hashed in beside the column, as
// the comment list's validator hashes it beside its own counters, which a new issue under the key
// reaches again too (commentListETag). It is the same fact, read the same way, that tells the
// event relay an event log that was reset under its cursor from one that merely went quiet
// (events.EventLogWasReset).
func (s *server) eventFeedETag(lastSeq int, createdAt time.Time, options eventListOptions, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "created=%d\nlast_seq=%d\nafter=%d\nbefore=%d\nhas_before=%t\ndescending=%t\nlimit=%d\n",
		createdAt.UnixMicro(), lastSeq, options.after, options.before, options.hasBefore, options.descending, options.limit)
	for _, id := range options.ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	for _, kind := range options.excludeTypes {
		_, _ = fmt.Fprintf(hash, "exclude_type=%s\n", kind)
	}
	return s.listETag(hash, trees)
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

// listEventLog pages the whole event log by id, whatever owns each event: an issue, a document,
// a project or nothing. It answers the events after ?after= (default 0) in ascending id order,
// at most ?limit= of them. Any authenticated caller may read it, as the events view on a page's
// live socket carries every event to them.
//
// Ids are not commit order (events.Broker.Append), so a caller that pages by the id of the last
// row it was answered would step over a lower id still open and never see it. The page is
// therefore capped at the safe horizon, at or below which every event is final, the same cap and
// the same wait GET /api/v1/references?since= reads under (sinceHorizon): every event committed
// before the request stands at or below it, so paging to the end of this answer skips nothing.
// At a cut the page also ends at the newest event id at the cut (newestEventIDAtTheCut). The wait
// for the horizon runs with no cut: it reads no table as it stood at the cut, and where the
// horizon observes through the shared pool, which binds each statement under a cut, the begin of
// its observation would be refused. A reader who does not see every project reads past the
// events the masks leave out (readVisibleEventPage), so a short page is the last up to the cap.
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
	if readsAsTheOwner(r.Context()) {
		events, err = s.readEventsAfterID(r.Context(), who, after, through, limit)
	} else {
		events, err = s.readVisibleEventPage(r.Context(), who, `e.id > $1 and e.id <= $2`, []any{after, through}, eventWalk{order: idOrder, limit: limit})
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events); err != nil {
		s.writeHandlerError(w, r, err)
		return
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
		return s.readEventRows(ctx, s.deps.Store.Pool, who, eventSelect+`
			where `+predicate+` and e.id = any($2)`+exclude+`
			order by e.seq asc
		`, arguments...)
	}
	if !readsAsTheOwner(ctx) {
		arguments := []any{ownerValue}
		where := predicate
		if options.descending {
			if options.hasBefore {
				where += " and e.seq < $2"
				arguments = append(arguments, options.before)
			}
		} else {
			where += " and e.seq > $2"
			arguments = append(arguments, options.after)
		}
		exclude, arguments := options.excludeTypesCondition(arguments...)
		return s.readVisibleEventPage(ctx, who, where+exclude, arguments, eventWalk{order: seqOrder, descending: options.descending, limit: options.limit})
	}
	if options.descending {
		if options.hasBefore {
			exclude, arguments := options.excludeTypesCondition(ownerValue, options.before, options.limit)
			return s.readEventRows(ctx, s.deps.Store.Pool, who, eventSelect+`
				where `+predicate+` and e.seq < $2`+exclude+`
				order by e.seq desc limit $3
			`, arguments...)
		}
		exclude, arguments := options.excludeTypesCondition(ownerValue, options.limit)
		return s.readEventRows(ctx, s.deps.Store.Pool, who, eventSelect+`
			where `+predicate+exclude+`
			order by e.seq desc limit $2
		`, arguments...)
	}
	exclude, arguments := options.excludeTypesCondition(ownerValue, options.after, options.limit)
	return s.readEventRows(ctx, s.deps.Store.Pool, who, eventSelect+`
		where `+predicate+` and e.seq > $2`+exclude+`
		order by e.seq asc limit $3
	`, arguments...)
}

// readEventsAfterID reads one page of the global event log in id order: at most limit of the
// events whose ids are in (after, through]. Ids are not commit order, so a reader that moves its
// cursor to a page's last row passes a through at or below the safe horizon (events.Horizon),
// where every event is final: no lower id the page skipped can commit later.
func (s *server) readEventsAfterID(ctx context.Context, who model.Actor, after, through int64, limit int) ([]model.Event, error) {
	return s.readEventRows(ctx, s.deps.Store.Pool, who, eventSelect+`
		where e.id > $1 and e.id <= $2
		order by e.id asc limit $3
	`, after, through, limit)
}

// readEventsAfterIDOnLog is readEventsAfterID for a reader whose cursor after is the id of an event
// it read with created_at afterAt (0 and the zero time before the first): the page holds rows only
// while that row still carries that created_at, in the statement's own snapshot. A reset of the log
// (e2e/seed.ts's delete with the table's sequence restarted, or `truncate events restart
// identity`) holds an ACCESS EXCLUSIVE lock on events until it commits, and the statement holds its
// ACCESS SHARE lock until it ends, so the reset lands wholly before or wholly after this read. A
// page read after a reset is therefore empty, never a page of the new log above the old cursor,
// which the reader would take for the events after the ones it read (events.EventLogWasReset
// tells the two cases apart). It reads on pool, which is the system pool for its one reader, the
// event stream relay's page of the whole log (eventStreamRelay.page).
func (s *server) readEventsAfterIDOnLog(ctx context.Context, pool *store.Pool, who model.Actor, after int64, afterAt time.Time, through int64, limit int) ([]model.Event, error) {
	return s.readEventRows(ctx, pool, who, eventSelect+`
		where e.id > $1 and e.id <= $2
		  and ($1 = 0 or exists (select 1 from events c where c.id = $1 and c.created_at = $4))
		order by e.id asc limit $3
	`, after, through, limit, afterAt)
}

// eventLogUnbrokenThrough is the id before the first one missing from the event log counted up
// from 1, or its newest id when none is missing: every id at or below it is a committed event.
// It reads the whole log, so feedEvents asks it only of a log that was reset beneath the relay,
// whose ids restart at 1 (`truncate events restart identity`) and which is as short as the time
// since that reset. It reads on the system store, as the server's own work: an id is missing from
// the log only where no event holds it, never where a viewer may not read the event that does.
func (s *server) eventLogUnbrokenThrough(ctx context.Context) (int64, error) {
	var through int64
	err := s.deps.System.Pool.QueryRow(ctx, `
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

// readEventRows reads the events query selects on pool, with each ask event's read-time fields
// and each post's marks read on the same pool: the request store's for a request's read, the
// system store's for the relay's page of the whole log.
func (s *server) readEventRows(ctx context.Context, pool *store.Pool, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
	events, err := s.readStoredEventRows(ctx, pool, query, arguments...)
	if err != nil {
		return nil, err
	}
	return s.prepareEventRows(ctx, pool, who, events)
}

func (s *server) readStoredEventRows(ctx context.Context, pool *store.Pool, query string, arguments ...any) ([]model.Event, error) {
	rows, err := pool.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// The loop only copies each row out, and the actors are decoded once the rows are read: pgx
	// holds the statement, and the pooled connection under it, until the last row is read, so
	// work done inside the loop keeps the connection from the pool and counts as database time
	// (store.requestTimer). A replay reads up to maxLiveReplay rows here.
	events := []model.Event{}
	actors := [][]byte{}
	for rows.Next() {
		var event model.Event
		var actor, payload []byte
		if err := rows.Scan(
			&event.ID,
			&event.IssueKey,
			&event.ArtifactID,
			&event.Project,
			&event.Seq,
			&event.Type,
			&actor,
			&event.Notify,
			&event.CreatedAt,
			&payload,
		); err != nil {
			return nil, err
		}
		event.Payload = json.RawMessage(payload)
		events = append(events, event)
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for index, actor := range actors {
		if err := json.Unmarshal(actor, &events[index].Actor); err != nil {
			return nil, fmt.Errorf("decode event actor: %w", err)
		}
	}
	return events, nil
}

func (s *server) prepareEventRows(ctx context.Context, pool *store.Pool, who model.Actor, events []model.Event) ([]model.Event, error) {
	if err := s.attachAskEventFields(ctx, pool, who, events); err != nil {
		return nil, err
	}
	if err := s.attachPostMarks(ctx, pool, events); err != nil {
		return nil, err
	}
	// A reader reads a receipt of a session it does not see as one of a session id that does not
	// exist (maskDeliveryEvents), and an issue it does not see as one that does not exist
	// (maskIssueEvents); a read with no viewer, the relay's page, reads them as stored.
	masked, changed, err := s.maskDeliveryEvents(ctx, pool, events)
	if err != nil {
		return nil, err
	}
	masked, _, err = s.maskIssueEvents(ctx, pool, masked, changed)
	return masked, err
}

// eventOrder is a column an event log is paged by, and each event's value of it.
type eventOrder struct {
	column string
	of     func(model.Event) int64
}

var (
	seqOrder = eventOrder{column: "e.seq", of: func(event model.Event) int64 { return int64(event.Seq) }}
	idOrder  = eventOrder{column: "e.id", of: func(event model.Event) int64 { return event.ID }}
)

// eventWalk is how readVisibleEventPage pages: by order, descending or not, at most limit events
// after the first skip the reader would be answered. largestRead is the route's largest page, the
// most rows one read asks for while events remain to skip.
type eventWalk struct {
	order       eventOrder
	descending  bool
	limit       int
	skip        int
	largestRead int
}

// readVisibleEventPage reads one page of the events where selects for a reader whose masks
// (prepareEventRows) can leave events out of the rows read. Each read goes past the last row
// examined before it and asks for limit rows, or, while events remain to skip, for the rest of the
// skip and limit together, up to largestRead, so a skip of n costs about n/largestRead reads
// rather than n/limit. The page keeps the visible events after the first skip of them until it
// holds limit or a read comes back short. So a short page is the last of where's range, and an
// offset or a cursor at the page's last event counts only answered events: a page full in the
// middle of a read leaves the rest of that read to the next page.
func (s *server) readVisibleEventPage(ctx context.Context, who model.Actor, where string, arguments []any, walk eventWalk) ([]model.Event, error) {
	comparison, direction, edge := ">", "asc", int64(0)
	if walk.descending {
		comparison, direction, edge = "<", "desc", int64(math.MaxInt64)
	}
	edgeArgument := len(arguments)
	arguments = append(slices.Clip(arguments), edge, walk.limit)
	statement := eventSelect + ` where ` + where + fmt.Sprintf(` and %[1]s %[2]s $%[3]d::bigint order by %[1]s %[4]s limit $%[5]d`,
		walk.order.column, comparison, edgeArgument+1, direction, edgeArgument+2)
	events := make([]model.Event, 0, walk.limit)
	skip := walk.skip
	for {
		read := walk.limit
		if skip > 0 {
			read = max(walk.limit, min(skip+walk.limit, walk.largestRead))
		}
		arguments[edgeArgument+1] = read
		source, err := s.readStoredEventRows(ctx, s.deps.Store.Pool, statement, arguments...)
		if err != nil {
			return nil, err
		}
		if len(source) == 0 {
			return events, nil
		}
		arguments[edgeArgument] = walk.order.of(source[len(source)-1])
		visible, err := s.prepareEventRows(ctx, s.deps.Store.Pool, who, source)
		if err != nil {
			return nil, err
		}
		skipped := min(skip, len(visible))
		skip -= skipped
		visible = visible[skipped:]
		events = append(events, visible[:min(len(visible), walk.limit-len(events))]...)
		if len(events) == walk.limit || len(source) < read {
			return events, nil
		}
	}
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
func (s *server) attachPostMarks(ctx context.Context, pool *store.Pool, events []model.Event) error {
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
	marks, err := s.readPostMarks(ctx, pool, ids)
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
// (postMarksStatement), with whether a comment's stored anchor quote is empty
// (postMarks.quoteCleared). Each row names the kind it came from, which the id alone does not say.
func (s *server) readPostMarks(ctx context.Context, pool *store.Pool, ids map[refs.ItemKind][]string) (map[postKey]postMarks, error) {
	marks := map[postKey]postMarks{}
	statement, arguments, err := postMarksStatement(ids)
	if err != nil || statement == "" {
		return marks, err
	}
	rows, err := pool.Query(ctx, statement, arguments...)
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

// postMarksStatement is readPostMarks' statement and its arguments: one select over the table of
// each kind that has an id to read, the table refs names for the kind, which owns the map of an
// item kind to its storage (refs.ItemKind.ItemTable), as postHistoryOwner reads it. Each id is
// matched by the uuid column itself, through the table's primary key, bound as the canonical uuids
// among ids (refs.CanonicalUUIDs), so a payload id that is not a uuid is left out rather than
// failing the read, as it would under a cast of the whole parameter: compared as text, the
// column's cast calls uuid_out, which is not leakproof, so under row security no index served it
// (form F1). No id to read is no statement, "".
func postMarksStatement(ids map[refs.ItemKind][]string) (string, []any, error) {
	// One select per kind that has an id to read, in a fixed order rather than a map's, each
	// with the parameter its ids are passed as.
	selects, arguments := []string{}, []any{}
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage} {
		posts := refs.CanonicalUUIDs(ids[kind])
		if len(posts) == 0 {
			continue
		}
		items, _, err := kind.ItemTable()
		if err != nil {
			return "", nil, err
		}
		quoteCleared := "false"
		if kind == refs.ItemComment {
			quoteCleared = "coalesce(anchor->>'quote' = '', false)"
		}
		arguments = append(arguments, posts)
		selects = append(selects, fmt.Sprintf(`
		select '%s'::text, id::text, edited_at, deleted_at, deleted_by, %s from %s
		where id = any($%d::text[]::uuid[]) and (edited_at is not null or deleted_at is not null)`, kind, quoteCleared, items, len(arguments)))
	}
	return strings.Join(selects, "\n\t\tunion all"), arguments, nil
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
func (s *server) attachAskEventFields(ctx context.Context, pool *store.Pool, who model.Actor, events []model.Event) error {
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
	if err := loadAskDetails(ctx, pool, who, askPointers); err != nil {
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
	if err := s.attachAskDocumentArtifacts(ctx, pool, payloads); err != nil {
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

// askEventShell is the ask attachAskPartIDs matches the stored parts against: its id and the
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

// attachAskEventPartIDs writes the part ids attachAskPartIDs read onto the payload's own options
// and answer, with the ask's part revision beside them, so a payload names each option it shows
// as every other read of the ask names it. An option or an answer no part of the ask stands for
// now - an ask.opened of an ask whose options an edit has since replaced, a superseded answer -
// carries no id, and an ask whose parts are not indexed yet no revision either: attachAskPartIDs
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
//
// It reads askDocumentArtifactsQuery for the canonical uuids among the payloads' ids.
func (s *server) attachAskDocumentArtifacts(ctx context.Context, pool *store.Pool, eventPayloads []decodedAskEventPayload) error {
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
	rows, err := pool.Query(ctx, askDocumentArtifactsQuery, refs.CanonicalUUIDs(askIDs))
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

// askDocumentArtifactsQuery is attachAskDocumentArtifacts' read of the asks $1 names and the
// documents their anchor and approval name. The asks are read by their uuid column itself, bound as
// canonical uuids, through asks' primary key, and the two documents' ids are read out of each ask's
// jsonb in a sub-select run with offset 0, so each join to artifacts compares its primary key with
// a plain column: under row security a cast of the ask's id to text, or a join condition that reads
// another table's jsonb, is held to be leaky, and the request role read asks and artifacts whole
// (form F1).
var askDocumentArtifactsQuery = `
	select a.id::text, aa.project_key, aa.slug, aa.name, aa.is_primary,
		pa.project_key, pa.slug, pa.name, pa.is_primary
	from (
		select a.id, ` + store.CastableUUID(`a.anchor->>'artifact_id'`) + ` as anchor_artifact,
		       (a.approval->>'artifact_id')::uuid as approval_artifact
		from asks a where a.id = any($1::text[]::uuid[])
		offset 0
	) a
	left join artifacts aa on aa.id = a.anchor_artifact
	left join artifacts pa on pa.id = a.approval_artifact`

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
