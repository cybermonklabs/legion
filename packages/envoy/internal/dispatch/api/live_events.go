package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The events view is the Dispatch event feed on a page's live socket: every committed event, in id
// order, one event frame each.
//
// Its live source is the process's event stream relay (event_stream_relay.go), which publishes
// every committed event it reads back out of Postgres - this process's and the other
// envoy-dispatch process's alike - up to the safe horizon (events.Horizon), in id order, each
// encoded once for every subscriber. A subscription takes its relay subscription together with the
// cursor the relay had published through when that feed began, which is what leaves no gap: every
// event at or below that cursor is final and is replayed here from the log, and every event above
// it reaches the relay subscription (feedEvents).
//
// That handover is also why a subscription that names no since starts where the relay stands
// rather than at a head a page asked for first: a page that read the newest id through a separate
// request and subscribed from it would lose an event that drew a lower id and committed after
// that read. The one head a page reads beforehand is GET /auth/whoami's event_head, which it reads
// before it starts any read the feed keeps current: an id at or below which every event is already
// final (eventFeedHead), so what commits after it stands above it and is the feed's to replay.
//
// What a resume is replayed is bounded (resolveEventReplay): past maxLiveReplay events or
// maxLiveReplayBytes of their encodings it is replayed nothing, and its events_start says
// replay_complete false, which is the page's cue to refresh everything it shows once. A
// subscription holds no record of what it replayed: the one id it keeps is the highest it has
// sent, so its state is bounded whatever the backlog was, and it is freed with the subscription
// when the page unsubscribes or the socket closes.
//
// The event log can be reset under a reader (the browser suite's e2e/reset.ts deletes its rows and
// restarts its ids; `truncate events restart identity` does the same): the ids restart at 1 and
// the relay, which notices, ends the generation and with it every open subscription, and each page
// subscribes again. A page only ever raises its
// cursor and never lowers it, so it resumes with a since above the new log's newest id. Unclamped,
// the live loop would then drop every event of the new log for ever, on a subscription that stays
// open: a reader silent for good, with nothing logged and nothing failed. So a since above the
// newest id starts where the relay stands, as no since does.

const (
	// maxLiveReplay and maxLiveReplayBytes bound what a resuming events subscription is replayed:
	// at most 3000 events, whose encodings (encodeLiveEvent, display trees included) total at most
	// 16 MiB. They bound the memory and the work of one replay, not a span of time: how many
	// events commit in a minute varies. A page further behind is replayed nothing and refreshes
	// what it shows, which costs less than sending it that backlog (resolveEventReplay).
	maxLiveReplay      = 3000
	maxLiveReplayBytes = 16 << 20
	// liveEventsBuffer is how many relayed events one events subscription may fall behind before
	// the relay's stream drops it: 64. A dropped subscription subscribes to the relay again and
	// catches up what it missed from the event log, within the replay's bounds
	// (resumeAfterOverflow).
	liveEventsBuffer = 64
)

// earlierPageSocketKey carries on a live socket's context whether the page that opened it is an
// earlier page: one that named its build and not the document-delete capability
// (webcaps.LiveSocketIsEarlierPage), read once at the upgrade (serveLiveSocket). Such a page
// cannot draw a document's restore, and its editor is torn down by the removal of a document it
// holds open, so its events subscription sends it neither (omittedFromAnEarlierPage).
type earlierPageSocketKey struct{}

// withEarlierPageSocket is ctx saying that an earlier page opened this socket. A socket of a page
// that can draw every event, the common one, costs no context value.
func withEarlierPageSocket(ctx context.Context, earlier bool) context.Context {
	if !earlier {
		return ctx
	}
	return context.WithValue(ctx, earlierPageSocketKey{}, true)
}

// earlierPageSocket reports what withEarlierPageSocket recorded, and false where it recorded
// nothing: a subscription of a current page's socket, and one no socket started (a test's).
func earlierPageSocket(ctx context.Context) bool {
	earlier, _ := ctx.Value(earlierPageSocketKey{}).(bool)
	return earlier
}

// startEventsView checks an events view and its resume, then starts the view's subscription. The
// view names its kind alone, and the resume the decimal id of the last event the page applied.
func (s *server) startEventsView(ctx context.Context, stream liveStreamer, sub string, view LiveView, resume *EventsLiveResume) (liveSubscription, *LiveError) {
	if view.Window != nil || view.Query != nil || view.At != nil || view.SessionID != nil {
		refusal := liveRefusal(sub, "INVALID_FRAME", "an events view names its kind and nothing else")
		return nil, &refusal
	}
	var since *int64
	if resume != nil {
		value, err := strconv.ParseInt(resume.Since, 10, 64)
		if err != nil || value < 0 {
			refusal := liveRefusal(sub, "INVALID_FRAME", "resume.since must be a decimal event id")
			return nil, &refusal
		}
		since = &value
	}
	return s.startEventsSubscription(ctx, stream, sub, since), nil
}

// startEventsSubscription starts sub's event feed on a goroutine of its own, after since when it
// is not nil, and returns at once. The goroutine writes the subscription's frames through stream
// until ctx ends or the subscription is stopped: events_start first, then the replay after the
// id it names, then the events the relay publishes, and an ended frame (behind) should the relay
// end its generation, a catch-up pass the replay's bounds, or a read fail.
func (s *server) startEventsSubscription(ctx context.Context, stream liveStreamer, sub string, since *int64) liveSubscription {
	return runSubscription(ctx, func(ctx context.Context) { s.feedEvents(ctx, stream, sub, since) })
}

// feedEvents is one events subscription's whole life: it returns once the subscription has ended,
// on its own or because ctx did.
//
// Event ids do not commit in id order across owners (events.Broker.Append), so a page's resume
// point and every point this subscription hands over at must be ones no later commit can fall at
// or below. The relay publishes only up to the safe horizon (events.Horizon), each event once and
// in id order, and the cursor it had published through, read together with the relay subscription
// (eventStreamRelay.subscribe), is the handover: every event at or below it is final and is
// replayed here from the log, within the replay's bounds, and every event above it reaches the
// relay subscription.
//
// The relay keeps a reset log's cursor until its reset check has run (resetCursor), which ends the
// generation and waits, on the next generation, for a horizon proven after the reset. A relay
// subscription taken meanwhile carries a published cursor that names a position in the old log:
// above the new log's newest id, or at an id whose row is gone or carries another created_at than
// the relay read (events.EventLogWasReset). Started there, the subscription would drop the new
// log's events up to it, or start and then be ended by the relay's reset, sending the page through
// a resubscribe and, for a page with no complete replay, the whole refresh it owes a gap. So the
// subscription waits for that reset, which ends the relay subscription, and subscribes again on
// the generation the relay starts next. A subscription with no since then replays from
// replacedFrom, read when it found the relay on the replaced log, rather than starting at the new
// generation's cursor: that cursor is taken under a horizon proven after the reset, so an event of
// the new log that commits while that proof is awaited can stand at or below it. replacedFrom is
// the id before the first one missing from the new log, whose ids restart at 1, which is every
// event committed then and none still open.
func (s *server) feedEvents(ctx context.Context, stream liveStreamer, sub string, since *int64) {
	// Fixed for the subscription's life, from the page that opened its socket.
	earlier := earlierPageSocket(ctx)
	replacedFrom := int64(-1)
	var subscription relaySubscription
	var subscribed bool
	defer func() {
		if subscribed {
			subscription.cancel()
		}
	}()
	var head int64
	behind := -1
	for {
		next, err := s.eventRelay.subscribe(ctx, liveEventsBuffer)
		if err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not subscribe to the event stream relay", err: err})
			return
		}
		if subscribed {
			subscription.cancel()
		}
		subscription, subscribed = next, true
		// The log's newest id, and the row at the relay's cursor, as they stand now, after the
		// relay subscription began. A cursor above the newest id, or one whose row is gone or
		// carries another created_at, is a relay whose reset check has not yet run. The same
		// statement counts what a resume is behind (eventSubscriptionCheck), so a resume reads
		// the pool once before its replay rather than twice.
		var cursorAt *time.Time
		if head, cursorAt, behind, err = eventSubscriptionCheck(ctx, s.deps.Store.Pool, subscription.head, since); err != nil {
			s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log's head", err: err})
			return
		}
		if !events.EventLogWasReset(subscription.head, subscription.headAt, head, cursorAt) {
			break
		}
		if since == nil && replacedFrom < 0 {
			if replacedFrom, err = s.eventLogUnbrokenThrough(ctx); err != nil {
				s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log's unbroken ids", err: err})
				return
			}
		}
		subscription.wake()
		// Whatever the relay publishes before its reset check is a position in the old log, so it
		// is dropped; the close is its reset ending this generation.
		for open := true; open; {
			select {
			case <-ctx.Done():
				return
			case _, open = <-subscription.events:
			}
		}
	}

	replay, err := s.resolveEventReplay(ctx, since, subscription.head, head, replacedFrom, behind)
	if err != nil {
		through := subscription.head
		s.endEventsAfterFailure(ctx, stream, sub, since, eventsEnd{reason: "could not read the event log", err: err, through: &through, lag: replay.lag})
		return
	}
	if stream.SendWait(ctx, liveEventsStart(sub, replay.start, replay.complete)) != nil {
		return
	}
	if !s.sendReplayedEvents(ctx, stream, sub, replay.events, earlier) {
		return
	}

	// The live loop skips an event at or below after, the highest id this subscription holds: it
	// starts at replay.after (the replay's last id, or what the page held through its since when
	// the relay stands behind it) and moves to each id the loop sends. The relay publishes into
	// this subscription only events above its head, each once and in strictly increasing id order,
	// so the replay's (replay.start, head] and the ids above after are together every event after
	// replay.start, each sent exactly once and in id order. One id, not a set: a relay standing
	// behind a subscription made after it sends ids at or below after - events this page has
	// already seen, or backlog a page with no since asked not to get - and the comparison is all
	// it takes to leave them out.
	//
	// A subscription that falls liveEventsBuffer events behind is dropped by the relay's stream,
	// which closes its channel while the generation runs on (Stream.Publish). The loop reads what
	// the channel still holds, subscribes again and catches up from the log what it missed after
	// after (resumeAfterOverflow), then goes on live on the new subscription. A backlog past the
	// replay's bounds ends the subscription instead: the page subscribes again from the last id
	// it applied, which resolves its position as any resume does.
	//
	// A reset reuses ids, and the comparison cannot tell this page apart from the events of the
	// log it was reading; the relay ends the generation at a reset instead, which ends this
	// subscription, and the page comes back on a new one, which clamps its since against the log
	// as it then stands.
	after := replay.after
	for {
		select {
		case <-ctx.Done():
			return
		case event, open := <-subscription.events:
			if open {
				if event.Event.ID <= after {
					continue
				}
				// An event the page cannot draw is passed over, and after moves past it, so a
				// catch-up after a relay drop does not read it again.
				if earlier && s.omittedFromAnEarlierPage(ctx, event.Event) {
					after = event.Event.ID
					continue
				}
				if stream.SendWait(ctx, liveEventFrame(sub, event)) != nil {
					return
				}
				after = event.Event.ID
				continue
			}
			select {
			case <-subscription.ended:
				// The relay ended this generation: the log was reset under its cursor. The page
				// subscribes again from the last id it applied. A shutdown ends the generation
				// too, but it closes the socket with 1012 and stops its writer (live_socket.go),
				// so no ended frame reaches the page then: this one is a reset's.
				endEventsBehind(ctx, stream, sub, after, eventsEnd{reason: "the event relay ended its run: the event log was reset, or the server is shutting down"})
				return
			default:
			}
			// Each drop logs one line, and so does what follows it: the catch-up, or the end. The
			// drop itself counts nothing, so its lag is unknown; the line after it says what the
			// catch-up counted.
			slog.Info("dispatch: the event relay dropped an events subscription that fell behind", "sub", sub, "after", after, "lag", replayLag{})
			next, caughtUp, end := s.resumeAfterOverflow(ctx, after)
			if end.reason != "" {
				endEventsBehind(ctx, stream, sub, after, end)
				return
			}
			subscription.cancel()
			subscription = next
			if !s.sendReplayedEvents(ctx, stream, sub, caughtUp.events, earlier) {
				slog.Info("dispatch: an events subscription stopped before it queued its catch-up", "sub", sub, "after", after, "through", caughtUp.after, "lag", caughtUp.lag)
				return
			}
			slog.Info("dispatch: an events subscription caught up from the event log after a relay drop", "sub", sub, "after", after, "through", caughtUp.after, "lag", caughtUp.lag)
			after = caughtUp.after
		}
	}
}

// sendReplayedEvents writes each replayed event's frame on sub, in order, passing over the events
// an earlier page cannot draw (omittedFromAnEarlierPage) when earlier says its page is one; false
// once the subscription has ended.
func (s *server) sendReplayedEvents(ctx context.Context, stream liveStreamer, sub string, events []relayedEvent, earlier bool) bool {
	for _, event := range events {
		if earlier && s.omittedFromAnEarlierPage(ctx, event.Event) {
			continue
		}
		if stream.SendWait(ctx, liveEventFrame(sub, event)) != nil {
			return false
		}
	}
	return true
}

// omittedFromAnEarlierPage reports whether event is one the earlier page this subscription serves
// is not sent, replayed or live (spec R7): a document's restore, which no such page can draw, and
// the removal of a document a delete has marked at least once, which would tear down the editor
// the page holds open on it and lose the input it has not saved. The removal of a document that
// carries no mark is the removal of an untouched document, which every build draws and which
// leaves nothing to come back to, so it goes out as it always has.
//
// The event_omission_off test hook sends every event, so a test can show what the omission stops.
func (s *server) omittedFromAnEarlierPage(ctx context.Context, event model.Event) bool {
	if !s.deps.SafeDeleteHooks.EventOmissionOn() {
		return false
	}
	switch event.Type {
	case artifactRestoredEventType:
		return true
	case artifactRemovedEventType:
	default:
		return false
	}
	document, named := removedDocumentID(event)
	if !named {
		// No document to read a mark of, so no delete of one this page holds open.
		return false
	}
	marked, err := s.documentDeleteMarked(ctx, document)
	if err != nil {
		// A removal the page should not have been sent costs it its editor and the input it has
		// not saved; one it is not sent costs it a row in a list until it reads the list again. So
		// a mark this read cannot judge is read as one that stands. A subscription that ended
		// meanwhile failed the read itself, and sends nothing more.
		if ctx.Err() != nil {
			return true
		}
		s.log().Warn("dispatch: an earlier page's events subscription could not read whether a removed document was marked deleted; it leaves the event out",
			"artifact", document, "error", err)
		return true
	}
	return marked
}

// removedDocumentID is the document an artifact.removed names in its payload (artifact_removal.go,
// deleteArtifactAs), in the spelling Postgres takes, and false where the payload names none.
func removedDocumentID(event model.Event) (string, bool) {
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return "", false
	}
	var named struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(payload, &named); err != nil {
		return "", false
	}
	parsed, err := uuid.Parse(named.Artifact.ID)
	if err != nil {
		return "", false
	}
	return parsed.String(), true
}

// documentDeleteMarked reports whether a delete has marked the document at least once:
// its row of artifact_deletions, which a delete writes and a restore keeps. One statement for each
// artifact.removed an earlier page's subscription judges, and none for any other event.
func (s *server) documentDeleteMarked(ctx context.Context, document string) (bool, error) {
	var marked bool
	if err := s.deps.Store.Pool.QueryRow(ctx,
		`select exists (select 1 from artifact_deletions where artifact_id = $1)`, document).Scan(&marked); err != nil {
		return false, fmt.Errorf("read whether the document was deleted: %w", err)
	}
	return marked, nil
}

// eventReplay is what one events subscription is replayed before its live events, or after an
// overflow (resumeAfterOverflow): the events to send, whether they are everything the page lacks
// (complete), the id its events_start names (start), the id at or below which the live loop
// skips an event (after), and what the replay's reads counted of the backlog (lag), for the
// lines that log a catch-up or an end.
type eventReplay struct {
	events   []relayedEvent
	complete bool
	start    int64
	after    int64
	lag      replayLag
}

// replayLag is what a replay's reads counted of the backlog they cover: its events, and the bytes
// of their encodings (encodeLiveEvent, display trees included), which are the bytes of the frames'
// `event` members. A read that meets its bound stops just past it rather than read on for a
// log line, so each count is exact, a lower bound, or was never taken. It logs as a group, lag:
// events and bytes, each with its measure beside it (events_measure, bytes_measure), which is
// exact, at_least or unknown, and an unknown count logs no number.
type replayLag struct {
	events, bytes lagCount
}

// LogValue builds the group in one buffer of the four attributes it can hold, with no slice per
// count.
func (lag replayLag) LogValue() slog.Value {
	var buffer [4]slog.Attr
	attrs := buffer[:0]
	if lag.events.measure != lagUnknown {
		attrs = append(attrs, slog.Int("events", lag.events.n))
	}
	attrs = append(attrs, slog.String("events_measure", lag.events.measure.String()))
	if lag.bytes.measure != lagUnknown {
		attrs = append(attrs, slog.Int("bytes", lag.bytes.n))
	}
	attrs = append(attrs, slog.String("bytes_measure", lag.bytes.measure.String()))
	return slog.GroupValue(attrs...)
}

// lagCount is one count of a replayLag: n, and how far n is known (measure). The zero value is a
// count nobody took, which logs as unknown rather than as 0.
type lagCount struct {
	n       int
	measure lagMeasure
}

// lagExactly and lagAtLeast are a count of n that is exact and one that is only a lower bound.
func lagExactly(n int) lagCount { return lagCount{n: n, measure: lagExact} }
func lagAtLeast(n int) lagCount { return lagCount{n: n, measure: lagLowerBound} }

// lagMeasure is how far a lagCount is known. It is one value of three, so a count is exact, a
// lower bound or not taken, and never a lower bound nobody took.
type lagMeasure uint8

const (
	// lagUnknown, the zero value, is a count nobody took, which logs no number.
	lagUnknown lagMeasure = iota
	// lagExact is the whole count.
	lagExact
	// lagLowerBound is a lower bound, where a read stopped just past its bound.
	lagLowerBound
)

// String is the measure as a line logs it: unknown, exact or at_least.
func (m lagMeasure) String() string {
	switch m {
	case lagExact:
		return "exact"
	case lagLowerBound:
		return "at_least"
	}
	return "unknown"
}

// resolveEventReplay answers a subscription whose relay subscription began at the cursor the relay
// had published through (published), with the log's newest id as it stood just after (head).
// Every event at or below published is final, so the rows a read takes now are the rows any later
// read would take, and the replay hands over to the live feed at published with no gap.
//
// A subscription that names no since asked for no backlog: it is replayed nothing, starts at
// published and is not complete. One that waited out a reset of the log (replacedFrom at or above
// zero) is replayed (replacedFrom, published] all the same: the new generation's cursor was taken
// under a horizon proven after the reset, so an event of the new log can stand at or below it.
//
// A resume at or below published is replayed (since, published] when that is at most maxLiveReplay
// events of at most maxLiveReplayBytes of encodings, and is then complete; past either bound it is
// replayed nothing and its page refreshes what it shows (replay_complete false is its signal).
// Rows are counted, not ids subtracted: ids have gaps. behind is that count when the caller's own
// read already took it (eventSubscriptionCheck), and below zero when it did not.
//
// A resume above published is either ahead of this process's relay or from a replaced log. When
// since is at or below head, the relay has not yet published what the page already holds (another
// process served it, or the newest commit is not yet read): nothing is replayed, the replay is
// complete, and the live loop skips what the relay publishes through since. When since is above
// head, the log was replaced under the page and the page, which only ever raises its cursor and
// never lowers it, resumes from an id of the old log: it is replayed nothing, is not complete and
// starts at published, so the new log's events reach it rather than sitting below a since that
// will never be passed.
//
// Its lag is what replayThrough counted, or nothing at all (unknown) where no replay was read: a
// subscription with no since and one from a replaced log. A resume the relay stands behind has
// no backlog to replay, which it counts as exactly none.
func (s *server) resolveEventReplay(ctx context.Context, since *int64, published, head, replacedFrom int64, behind int) (eventReplay, error) {
	if since == nil {
		if replacedFrom < 0 {
			return eventReplay{start: published, after: published}, nil
		}
		return s.replayThrough(ctx, min(replacedFrom, published), published, false, -1)
	}
	resume := *since
	if resume > published {
		if resume <= head {
			return eventReplay{complete: true, start: resume, after: resume, lag: replayLag{events: lagExactly(0), bytes: lagExactly(0)}}, nil
		}
		return eventReplay{start: published, after: published}, nil
	}
	return s.replayThrough(ctx, resume, published, true, behind)
}

// replayThrough is the bounded replay of (from, published]: every event there, each encoded once,
// when they are at most maxLiveReplay of them and their encodings total at most maxLiveReplayBytes,
// and complete says so in the events_start. Past either bound nothing is replayed and the
// subscription starts at published, not complete, so its page refreshes what it shows. behind is
// how many events stand there, counted up to maxLiveReplay+1, or below zero when the caller has not
// counted them, and it counts them itself.
//
// Its lag is what those reads counted, and it answers the lag beside the error of a read that
// fails after the count. A count past maxLiveReplay is a lower bound, and no event is encoded. A
// backlog past maxLiveReplayBytes has its exact count, and its bytes are a lower bound: the
// encodings through the first event past that bound. Neither read goes on for a log line.
func (s *server) replayThrough(ctx context.Context, from, published int64, complete bool, behind int) (eventReplay, error) {
	if behind < 0 {
		if err := s.deps.Store.Pool.QueryRow(ctx, `
			select count(*) from (select 1 from events where id > $1 and id <= $2 order by id limit $3) as behind
		`, from, published, maxLiveReplay+1).Scan(&behind); err != nil {
			return eventReplay{}, err
		}
	}
	if behind > maxLiveReplay {
		return eventReplay{start: published, after: published, lag: replayLag{events: lagAtLeast(behind)}}, nil
	}
	lag := replayLag{events: lagExactly(behind)}
	// The replay serves whoever subscribed, and this read resolves no credential of theirs, so it
	// reads as one that proves no author: an ask reserved for its author carries no detail here
	// (refs' visibility registry).
	missed, err := s.readEventsAfterID(ctx, model.Actor{}, from, published, maxLiveReplay)
	if err != nil {
		return eventReplay{lag: lag}, err
	}
	replayed := make([]relayedEvent, 0, len(missed))
	size := 0
	for _, event := range missed {
		encoded, err := encodeLiveEvent(event)
		if err != nil {
			return eventReplay{lag: lag}, err
		}
		size += len(encoded)
		if size > maxLiveReplayBytes {
			lag.bytes = lagAtLeast(size)
			return eventReplay{start: published, after: published, lag: lag}, nil
		}
		replayed = append(replayed, relayedEvent{Event: event, Encoded: encoded})
	}
	lag.bytes = lagExactly(size)
	return eventReplay{events: replayed, complete: complete, start: from, after: published, lag: lag}, nil
}

// resumeAfterOverflow answers a subscription the relay dropped, holding every event through after:
// a new relay subscription and what it missed, (after, published] of that new subscription,
// resolved as a resume from after (resolveEventReplay). The new subscription is made before the
// caller cancels the dropped one, so the generation runs on between them. A catch-up that is not
// complete (past the replay's bounds, or from a log reset meanwhile) or that failed answers why in
// end, whose reason is empty for one that caught up: the subscription then ends, and its page
// subscribes again from the last id it applied. Which bound a backlog passed is the count its
// read stopped at (replayThrough); a failed read and a reset name no bound.
func (s *server) resumeAfterOverflow(ctx context.Context, after int64) (relaySubscription, eventReplay, eventsEnd) {
	next, err := s.eventRelay.subscribe(ctx, liveEventsBuffer)
	if err != nil {
		return relaySubscription{}, eventReplay{}, eventsEnd{reason: "could not subscribe to the event stream relay", err: err}
	}
	head, cursorAt, behind, err := eventSubscriptionCheck(ctx, s.deps.Store.Pool, next.head, &after)
	var end eventsEnd
	switch {
	case err != nil:
		end = eventsEnd{reason: "could not read the event log's head", err: err}
	case events.EventLogWasReset(next.head, next.headAt, head, cursorAt):
		end = eventsEnd{reason: "the event log was reset"}
	default:
		caughtUp, err := s.resolveEventReplay(ctx, &after, next.head, head, -1, behind)
		end = eventsEnd{err: err, lag: caughtUp.lag}
		switch {
		case err != nil:
			end.reason = "could not read the event log"
		case caughtUp.lag.events.measure == lagLowerBound:
			end.reason = "past the replay's event bound"
		case caughtUp.lag.bytes.measure == lagLowerBound:
			end.reason = "past the replay's byte bound"
		case !caughtUp.complete:
			// A resume above the log's head: the log was reset since the subscription sent after.
			end.reason = "the event log was reset"
		default:
			return next, caughtUp, eventsEnd{}
		}
	}
	through := next.head
	end.through = &through
	next.cancel()
	return relaySubscription{}, eventReplay{}, end
}

// eventSubscriptionCheck is events.EventCursorCheck for an events subscription whose relay
// subscription began at cursor, and in the same statement how many events a resume from since
// stands behind it: the rows of (since, cursor], counted up to maxLiveReplay+1, which is all the
// bound needs (replayThrough). behind is -1 when there is nothing to count: no since, or a since
// above the cursor, which resolveEventReplay answers without a replay read. One statement, so a
// resume waits for the shared pool once before its replay read rather than twice: on a restart
// every page resumes at once, behind every request queued for a connection.
func eventSubscriptionCheck(ctx context.Context, q queryer, cursor int64, since *int64) (maxID int64, cursorAt *time.Time, behind int, err error) {
	if err := q.QueryRow(ctx, `
		select coalesce((select max(id) from events), 0), (select created_at from events where id = $1),
			case when $2::bigint is null or $2::bigint > $1 then -1
			else (select count(*) from (select 1 from events where id > $2::bigint and id <= $1 order by id limit $3) as b)::int end
	`, cursor, since, maxLiveReplay+1).Scan(&maxID, &cursorAt, &behind); err != nil {
		return 0, nil, 0, err
	}
	return maxID, cursorAt, behind, nil
}

// endEventsAfterFailure ends a subscription whose read failed, which end names, with an ended frame
// (behind), so its page subscribes again from the last id it applied. It waits the relay's own
// retry on the server's clock first: a page answers the end of a feed that had started by
// subscribing again at once, and a read that keeps failing (a database that does not answer)
// would otherwise have the page and the subscription take turns as fast as the failure comes back.
// An end that comes before the feed's events_start, as every end does while the head cannot be
// read, the page answers after its own doubling backoff. A subscription whose own context ended
// (stopped, or its socket closed) sends nothing: that is why its read failed. It warns of the
// failure before it waits, and logs the ended frame as every end does (endEventsBehind), where
// the subscription stood at its since.
func (s *server) endEventsAfterFailure(ctx context.Context, stream liveStreamer, sub string, since *int64, end eventsEnd) {
	if ctx.Err() != nil {
		return
	}
	s.log().Warn("dispatch: an events subscription "+end.reason+"; it ends, and its page subscribes again", "error", end.err)
	if s.clock().Sleep(ctx, eventRelayRetry) != nil {
		return
	}
	after := int64(-1)
	if since != nil {
		after = *since
	}
	endEventsBehind(ctx, stream, sub, after, end)
}

// eventsEnd is why an events subscription ends as behind, for the line that logs its ended frame
// (endEventsBehind): what happened (reason), the error of the read that failed, nil where none
// did, the relay's cursor its replay or catch-up counted to (through), nil where none was taken,
// and what that read counted of the backlog (lag).
type eventsEnd struct {
	reason  string
	err     error
	through *int64
	lag     replayLag
}

// endEventsBehind ends sub with an ended frame (behind), so its page subscribes again from the last
// id it applied, and logs that end once the frame's send has answered. The line holds its reason;
// where the subscription stood: after, the id it holds every event through, below zero for a
// subscription that named no since and has not started, which the line then leaves out, and
// through; its lag; and whether the frame was queued for the socket. A frame is not queued once
// the socket or the subscription has ended, and the line then says so (queued false) rather than
// claim the page was told. Where a read failed, the line is a warning and carries its error.
func endEventsBehind(ctx context.Context, stream liveStreamer, sub string, after int64, end eventsEnd) {
	queued := stream.SendWait(ctx, liveEnded(sub, liveEndedBehind)) == nil
	attrs := []any{"sub", sub, "reason", end.reason}
	if after >= 0 {
		attrs = append(attrs, "after", after)
	}
	if end.through != nil {
		attrs = append(attrs, "through", *end.through)
	}
	attrs = append(attrs, "lag", end.lag, "queued", queued)
	if end.err != nil {
		slog.Warn("dispatch: an events subscription ended as behind", append(attrs, "error", end.err)...)
		return
	}
	slog.Info("dispatch: an events subscription ended as behind", attrs...)
}

// liveEventsStart is the frame opening sub, a subscription that starts after the event since;
// replayComplete says its replay covers every event the page missed.
func liveEventsStart(sub string, since int64, replayComplete bool) LiveEventsStart {
	return LiveEventsStart{Type: "events_start", Sub: sub, Since: strconv.FormatInt(since, 10), ReplayComplete: replayComplete}
}

// liveEventFrame is event's frame on sub: its decimal id and its own JSON encoding, byte for byte,
// which is what a page reads every event as. The relay encodes each live event once for every
// subscriber and a replay encodes each missed event once, so a frame sent live and the same frame
// replayed carry the same bytes.
func liveEventFrame(sub string, event relayedEvent) LiveEventFrame {
	return LiveEventFrame{
		Type: "event", Sub: sub, ID: strconv.FormatInt(event.Event.ID, 10), Event: event.Encoded,
	}
}

// encodeLiveEvent is one event's own JSON encoding, which a frame carries whole. Its trees ride
// in the envelope's own `trees` map, always: a browser cannot set Dispatch-Trees on a socket, and
// a page reads every event it is handed the same way whether it arrived here or through a REST
// read.
//
// An encoding builds its trees and copies none: it is one event on its way to the sockets
// watching now, with no request behind it to take a connection from, and the text it carries was
// written a moment ago, so the table is the slower of the two ways to the same bytes. The build
// leaves them in this process's cache for the reads that follow. It runs here, where the event is
// encoded, rather than in the frame: the relay encodes a live event once for every subscriber, so
// the trees of one event are built once however many sockets are watching.
func encodeLiveEvent(event model.Event) ([]byte, error) {
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}
