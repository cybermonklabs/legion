package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func eventFeedFrame(t *testing.T, client *socketClient, what string) any {
	t.Helper()
	if client.database == nil {
		t.Fatalf("waiting for %s on a socket whose server's database no one named (servedBy)", what)
	}
	arrived := horizontest.WaitInProcess(t, what, client.arrival(), client.database)
	if arrived.ended {
		t.Fatalf("the socket ended (%v) waiting for %s", arrived.err, what)
	}
	return decodeSocketFrame(t, arrived.data)
}

func eventFeedEvent(t *testing.T, client *socketClient, sub string) LiveEventFrame {
	t.Helper()
	frame := eventFeedFrame(t, client, "an event of "+sub)
	event, ok := frame.(LiveEventFrame)
	if !ok || event.Sub != sub {
		t.Fatalf("frame = %+v, want an event of %s", frame, sub)
	}
	return event
}

func (c *socketClient) servedBy(database *store.Store) *socketClient {
	c.database = database
	return c
}

func eventHead(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&head); err != nil {
		t.Fatalf("read the event log's head: %v", err)
	}
	return head
}

func subscribeEvents(t *testing.T, client *socketClient, sub string, since *int64) int64 {
	t.Helper()
	sendEventsSubscribe(t, client, sub, since)
	return eventsStartID(t, client, sub)
}

func subscribeEventsStart(t *testing.T, client *socketClient, sub string, since *int64) LiveEventsStart {
	t.Helper()
	sendEventsSubscribe(t, client, sub, since)
	return eventsStart(t, client, sub)
}

func sendEventsSubscribe(t *testing.T, client *socketClient, sub string, since *int64) {
	t.Helper()
	resume := ""
	if since != nil {
		resume = `{"since":"` + strconv.FormatInt(*since, 10) + `"}`
	}
	client.send(t, liveSubscribe(sub, eventsView(), resume))
}

func eventsStart(t *testing.T, client *socketClient, sub string) LiveEventsStart {
	t.Helper()
	frame := eventFeedFrame(t, client, "the events_start of "+sub)
	start, ok := frame.(LiveEventsStart)
	if !ok || start.Sub != sub {
		t.Fatalf("the first frame of %s = %+v, want its events_start", sub, frame)
	}
	return start
}

func eventsStartID(t *testing.T, client *socketClient, sub string) int64 {
	t.Helper()
	start := eventsStart(t, client, sub)
	id, err := strconv.ParseInt(start.Since, 10, 64)
	if err != nil {
		t.Fatalf("events_start.since = %q, not a decimal event id: %v", start.Since, err)
	}
	return id
}

type feedEvent struct {
	ID       int64           `json:"id"`
	IssueKey *string         `json:"issue_key"`
	Type     string          `json:"type"`
	Payload  json.RawMessage `json:"payload"`
}

func nextEvent(t *testing.T, client *socketClient, sub string) (LiveEventFrame, feedEvent) {
	t.Helper()
	frame := eventFeedEvent(t, client, sub)
	var event feedEvent
	if err := json.Unmarshal(frame.Event, &event); err != nil {
		t.Fatalf("decode the event of %s's frame %+v: %v", sub, frame, err)
	}
	if frame.ID != strconv.FormatInt(event.ID, 10) {
		t.Fatalf("%s's frame names id %q for event %d", sub, frame.ID, event.ID)
	}
	return frame, event
}

func nextEventID(t *testing.T, client *socketClient, sub string) int64 {
	t.Helper()
	_, event := nextEvent(t, client, sub)
	return event.ID
}

func eventOfType(t *testing.T, client *socketClient, sub, eventType string) (LiveEventFrame, feedEvent) {
	t.Helper()
	for range maxLiveReplay {
		frame, event := nextEvent(t, client, sub)
		if event.Type == eventType {
			return frame, event
		}
	}
	t.Fatalf("no %s event reached %s", eventType, sub)
	return LiveEventFrame{}, feedEvent{}
}

func renameIssue(t *testing.T, handler http.Handler, key, title string) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{
		"title": title,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("rename %s to %q: status=%d body=%s", key, title, response.Code, response.Body.String())
	}
}

func seedEvents(t *testing.T, database *store.Store, key string, count, pad int) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, issues.last_seq + value, 'seeded', jsonb_build_object('kind', 'session', 'id', 'seed'),
			jsonb_build_object('seq', value, 'pad', repeat('x', $3::int)), false
		from issues, generate_series(1, $2::int) as value
		where issues.key = $1
	`, key, count, pad); err != nil {
		t.Fatalf("seed %d events of %s: %v", count, key, err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set last_seq = last_seq + $2::int where key = $1`, key, count); err != nil {
		t.Fatalf("move %s's sequence past the seeded events: %v", key, err)
	}
	return eventHead(t, database)
}

func createPlainIssue(t *testing.T, handler http.Handler, project string) string {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project + " project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": "Issue",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

func TestTheEventFeedReplaysThenStreamsACommittedEvent(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")

	client := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, client, "events", new(int64(0))); start != 0 {
		t.Fatalf("events_start.since = %d, want the 0 the page resumed from", start)
	}
	if _, project := nextEvent(t, client, "events"); project.Type != "project.created" {
		t.Fatalf("first replayed event = %+v, want project.created", project)
	}
	if _, replayed := nextEvent(t, client, "events"); replayed.Type != "issue.created" || replayed.IssueKey == nil || *replayed.IssueKey != "TEST-1" {
		t.Fatalf("second replayed event = %+v, want issue.created of TEST-1", replayed)
	}

	renameIssue(t, rig.handler, issue, "Renamed")
	if _, live := nextEvent(t, client, "events"); live.Type != "issue.updated" || !strings.Contains(string(live.Payload), `"title":"Renamed"`) {
		t.Fatalf("live event = %+v, want the rename's issue.updated", live)
	}

	resumed := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, resumed, "events", new(int64(2))); start != 2 {
		t.Fatalf("the resumed subscription's events_start.since = %d, want 2", start)
	}
	if _, event := nextEvent(t, resumed, "events"); event.ID != 3 || event.Type != "issue.updated" {
		t.Fatalf("resumed replay = %+v, want event 3, the issue.updated", event)
	}
}

// A person's socket and a bearer's are both served the feed.
func TestTheEventFeedServesAPersonAndABearer(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Issue", "A spec")
	person := rig.dialBuild(t, "dev", asUser("alice"))
	bearer := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, person, "feed", nil)
	subscribeEvents(t, bearer, "feed", nil)
	renameIssue(t, rig.handler, issue.Key, "Seen by both")
	for name, client := range map[string]*socketClient{"the person": person, "the bearer": bearer} {
		if _, event := eventOfType(t, client, "feed", "issue.updated"); !strings.Contains(string(event.Payload), "Seen by both") {
			t.Errorf("%s was sent %+v, want the rename", name, event)
		}
	}
}

// A resuming subscription whose since is at or below the log's head is replayed everything after
// it, and its events_start says so (replay_complete), so a page owes no refresh for the gap; a
// subscription with no resume (nothing replayed) and a since above the head (an id of a log since
// replaced) say it is not.
func TestTheEventFeedSaysWhenItsReplayCoversTheGap(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	createInteractionIssue(t, rig.handler, "TEST", "Replayed", "A spec")
	head := eventHead(t, rig.database)

	for _, subscription := range []struct {
		name  string
		since *int64
		want  LiveEventsStart
	}{
		{name: "cold", since: nil, want: liveEventsStart("feed", head, false)},
		{name: "resuming below the head", since: new(head - 1), want: liveEventsStart("feed", head-1, true)},
		{name: "resuming at the head", since: new(head), want: liveEventsStart("feed", head, true)},
		{name: "since above the head", since: new(head + 100), want: liveEventsStart("feed", head, false)},
	} {
		t.Run(subscription.name, func(t *testing.T) {
			client := rig.dial(t, withBearer("agent-token"))
			if start := subscribeEventsStart(t, client, "feed", subscription.since); start != subscription.want {
				t.Fatalf("events_start = %+v, want %+v", start, subscription.want)
			}
		})
	}
}

// A resume exactly maxLiveReplay events behind is replayed every one of them, in order, says so
// with replay_complete (its page then owes no refresh), and goes on to the live events, each once.
func TestTheEventFeedReplaysAResumeAtTheBoundInFullThenStreamsLive(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	since := eventHead(t, rig.database)
	backlog := seedEvents(t, rig.database, issue, maxLiveReplay, 0)

	client := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEventsStart(t, client, "events", &since); start != liveEventsStart("events", since, true) {
		t.Fatalf("events_start = %+v on a resume %d events behind, want it complete from %d", start, maxLiveReplay, since)
	}
	for want := since + 1; want <= backlog; want++ {
		if id := nextEventID(t, client, "events"); id != want {
			t.Fatalf("the replay sent event %d, want %d", id, want)
		}
	}
	renameIssue(t, rig.handler, issue, "Renamed after the replay")
	renameIssue(t, rig.handler, issue, "Renamed again")
	last := eventHead(t, rig.database)
	for want := backlog + 1; want <= last; want++ {
		if id := nextEventID(t, client, "events"); id != want {
			t.Fatalf("the live event %d followed the replay, want %d", id, want)
		}
	}
}

// A resume one event past maxLiveReplay behind, and one whose frames would total more than
// maxLiveReplayBytes, are each replayed nothing: their events_start says replay_complete false,
// which is the page's cue to refresh what it shows, and the subscription stays open for the live
// events.
func TestTheEventFeedSendsNoReplayPastItsBounds(t *testing.T) {
	t.Parallel()
	for name, backlog := range map[string]struct{ count, pad int }{
		"past the event bound": {count: maxLiveReplay + 1},
		"past the byte bound":  {count: maxLiveReplay, pad: maxLiveReplayBytes / maxLiveReplay},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
			issue := createPlainIssue(t, rig.handler, "TEST")
			since := eventHead(t, rig.database)
			head := seedEvents(t, rig.database, issue, backlog.count, backlog.pad)

			client := rig.dial(t, withBearer("agent-token"))
			if start := subscribeEventsStart(t, client, "events", &since); start != liveEventsStart("events", head, false) {
				t.Fatalf("events_start = %+v on a resume %s, want nothing replayed from %d", start, name, head)
			}
			renameIssue(t, rig.handler, issue, "Renamed "+name)
			live := eventHead(t, rig.database)
			if id := nextEventID(t, client, "events"); id != live {
				t.Fatalf("the first frame is event %d, want only the live %d and no replayed one", id, live)
			}
		})
	}
}

// The byte bound stands apart from the event bound and counts every byte a replayed frame's event
// carries (encodeLiveEvent), the display tree of a comment's markdown body among them: a resume far
// fewer than maxLiveReplay events behind, whose encodings total exactly maxLiveReplayBytes, is
// replayed every one of them and is complete, and the same backlog one byte larger is replayed
// nothing. Each byte of the last event's pad is one byte of its encoding, so the test sets that
// pad from the backlog's encodings, read and encoded as the replay reads and encodes them.
func TestTheEventFeedReplaysExactlyItsByteBoundAndNotOneByteMore(t *testing.T) {
	t.Parallel()
	for name, past := range map[string]int{"exactly the byte bound": 0, "one byte past it": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
			issue := createPlainIssue(t, rig.handler, "TEST")
			since := eventHead(t, rig.database)
			if posted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "**Replay** every byte of this.",
			}, "alice"); posted.Code != http.StatusCreated {
				t.Fatalf("post the comment: status=%d body=%s", posted.Code, posted.Body.String())
			}
			seedEvents(t, rig.database, issue, 15, 1<<20)
			head := seedEvents(t, rig.database, issue, 1, 0)
			encoded := func() int {
				t.Helper()
				backlog, err := rig.served.readEventsAfterID(t.Context(), model.Actor{}, since, head, maxLiveReplay)
				if err != nil {
					t.Fatalf("read the backlog: %v", err)
				}
				total := 0
				for _, event := range backlog {
					encoding, err := encodeLiveEvent(event)
					if err != nil {
						t.Fatalf("encode event %d: %v", event.ID, err)
					}
					total += len(encoding)
				}
				return total
			}
			want := maxLiveReplayBytes + past
			pad := want - encoded()
			if pad < 0 {
				t.Fatalf("the backlog's encodings are %d bytes past %d before the last event's pad", -pad, want)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update events set payload = jsonb_set(payload, '{pad}', to_jsonb(repeat('x', $2::int))) where id = $1
			`, head, pad); err != nil {
				t.Fatalf("pad the last event: %v", err)
			}
			if total := encoded(); total != want {
				t.Fatalf("the backlog's encodings total %d bytes, want %d", total, want)
			}

			client := rig.dial(t, withBearer("agent-token"))
			start := subscribeEventsStart(t, client, "events", &since)
			if past > 0 {
				if start != liveEventsStart("events", head, false) {
					t.Fatalf("events_start = %+v on a backlog of %d bytes, want nothing replayed from %d", start, want, head)
				}
			} else {
				if start != liveEventsStart("events", since, true) {
					t.Fatalf("events_start = %+v on a backlog of exactly %d bytes, want it complete from %d", start, want, since)
				}
				sent, trees := 0, 0
				for last := since; last < head; {
					frame, event := nextEvent(t, client, "events")
					if event.ID <= last {
						t.Fatalf("the replay sent event %d after %d", event.ID, last)
					}
					last = event.ID
					sent += len(frame.Event)
					var carried struct {
						Trees map[string]json.RawMessage `json:"trees"`
					}
					if err := json.Unmarshal(frame.Event, &carried); err != nil {
						t.Fatalf("decode the frame of event %d: %v", event.ID, err)
					}
					if _, held := carried.Trees["payload.body"]; held {
						trees++
					}
				}
				if sent != want {
					t.Fatalf("the replayed frames carry %d bytes of events, want the %d the bound allows", sent, want)
				}
				if trees == 0 {
					t.Fatal("no replayed frame carries the comment body's tree")
				}
			}
			renameIssue(t, rig.handler, issue, "Renamed "+name)
			if id := nextEventID(t, client, "events"); id <= head {
				t.Fatalf("event %d followed the events_start, want only live events above %d", id, head)
			}
		})
	}
}

// TestTheEventFeedResumeCursorOrdersConcurrentEventCommits: writes to two issues take no lock in
// common (events.Broker.Append), so a lower event id can commit after a higher one: tx A appends
// on issue X (id a) and stays open while tx B appends on issue Y (id b > a) and commits. A page
// resuming from just before a must be sent nothing while A is open, then a and b in that order, on
// the subscription it holds and on a fresh resume alike. Reading the log by `id > since` alone, the
// catch-up would send b at once and move the page past a, which would then never reach it. The
// catch-up and the live feed hand over at the relay's published cursor, which is read only up to
// the horizon (events.Horizon), and that stays below a while A is open.
func TestTheEventFeedResumeCursorOrdersConcurrentEventCommits(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	reads := reportRelayReads(rig.served.eventRelay)
	issue := createPlainIssue(t, rig.handler, "TEST")
	other := createPlainIssue(t, rig.handler, "OTHER")
	subscribeEvents(t, rig.dial(t, withBearer("agent-token")), "starter", nil)

	drainRelayReads(reads)
	low, high, commitLow := appendOutOfOrder(t, rig.database, rig.served.deps.Events, issue, other)
	resume := func(sub string) *socketClient {
		t.Helper()
		client := rig.dial(t, withBearer("agent-token"))
		if start := subscribeEvents(t, client, sub, new(low-1)); start != low-1 {
			t.Fatalf("%s's events_start.since = %d, want the %d it resumed from", sub, start, low-1)
		}
		return client
	}
	open := resume("open")
	awaitRelayReadBelow(t, rig.served.eventRelay, reads, low, events.GapUnproven)
	expectNoEventAbove(t, open, "open", low-1, "while the lower id is still open")

	commitLow()
	expectEventsInOrder(t, open, "open", low, high)
	expectEventsInOrder(t, resume("resumed"), "resumed", low, high)
}

// TestTheEventFeedDoesNotResendAnEventAtOrBelowItsSince covers a since above the relay's published
// cursor. The relay is one per process and can stand behind a subscription opened after it: a page
// resuming from the last id it was sent, which this process's relay has not yet read up to. The
// relay then publishes into that subscription ids at or below its since, events the page already
// has; forwarding them would show it an event twice.
//
// The live loop drops every id at or below max(since, published), and that is safe because the
// relay publishes into a subscription only ids above published, in strictly increasing order: no
// event above since can arrive later below it.
func TestTheEventFeedDoesNotResendAnEventAtOrBelowItsSince(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	fake := newRelayClock(t, rig.served.eventRelay)
	issue := createPlainIssue(t, rig.handler, "TEST")

	subscribeEvents(t, rig.dial(t, withBearer("agent-token")), "cold", nil)
	renameIssue(t, rig.handler, issue, "Renamed")
	since := eventHead(t, rig.database)

	client := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, client, "resumed", new(since)); start != since {
		t.Fatalf("events_start.since = %d, want the %d the page resumed from", start, since)
	}
	if published := relayPublished(rig.served.eventRelay); published >= since {
		t.Fatalf("the relay published through %d while its clock stood still (since %d): the relay-behind case was not built", published, since)
	}
	renameIssue(t, rig.handler, issue, "Renamed again")
	arrived := client.arrival()
	var got socketArrival
	horizontest.PollInProcess(t, "an event of resumed", rig.database, func() bool {
		select {
		case got = <-arrived:
			return true
		default:
			fake.stepOwn()
			return false
		}
	})
	if got.ended {
		t.Fatalf("the socket ended (%v) waiting for an event of resumed", got.err)
	}
	frame := decodeSocketFrame(t, got.data)
	event, ok := frame.(LiveEventFrame)
	if !ok || event.Sub != "resumed" {
		t.Fatalf("frame = %+v, want an event of resumed", frame)
	}
	if id := mustEventFrameID(t, event); id <= since {
		t.Fatalf("live event id = %d, want an id above the subscription's since %d", id, since)
	}
}

// TestTheEventFeedColdStartSendsNoBacklogAndDeliversTheNextCommit: a cold subscription (no since)
// resolves its own head inside the subscription, after it has subscribed to the relay. It is sent
// nothing already committed, which is the backlog it asked not to get, and everything committing
// after it, which lands in its relay subscription however its catch-up went. A page that read its
// head through a separate request first would lose an event committing between that request and
// this subscription: invisible to the catch-up (id <= since) and to a relay subscription made only
// afterwards.
func TestTheEventFeedColdStartSendsNoBacklogAndDeliversTheNextCommit(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Issue", "A spec")
	backlog := eventHead(t, rig.database)
	client := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, client, "events", nil); start < backlog {
		t.Fatalf("a cold subscription starts after event %d, below the head %d it opened on", start, backlog)
	}

	renameIssue(t, rig.handler, issue.Key, "Renamed")
	live := eventHead(t, rig.database)
	for id := int64(0); id != live; {
		id = nextEventID(t, client, "events")
		if id <= backlog {
			t.Fatalf("a cold subscription was sent event %d, backlog at or below the head %d it opened on", id, backlog)
		}
	}
}

// A cold subscription's events_start names the cursor the relay had published through when its
// relay subscription began, which is at or below the log's newest id and never above it: the page
// holding no cursor adopts it and resumes from it without a gap, since every event above it is the
// subscription's to send. The commit right after it reaches the subscription.
func TestAColdSubscriptionStartsAtTheRelaysPublishedCursor(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	client := rig.dial(t, withBearer("agent-token"))
	start := subscribeEvents(t, client, "events", nil)
	published := relayPublished(rig.served.eventRelay)
	if head := eventHead(t, rig.database); start != published || start > head {
		t.Fatalf("a cold subscription starts after event %d, want the relay's published cursor %d, at or below the log's newest id %d", start, published, head)
	}

	renameIssue(t, rig.handler, issue, "Renamed after the start")
	for {
		_, event := nextEvent(t, client, "events")
		if event.ID <= start {
			t.Fatalf("event %d reached a subscription that starts after %d", event.ID, start)
		}
		if event.Type == "issue.updated" && strings.Contains(string(event.Payload), "Renamed after the start") {
			return
		}
	}
}

// A since above the log's newest id is an id of a log this one replaced (or no id at all): the
// subscription starts where a cold one does, at the relay's published cursor, rather than at that
// since, which would drop every event of the log as it now stands; and it is served what commits
// next.
func TestASinceAboveTheHeadStartsAtTheRelaysPublishedCursor(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	client := rig.dial(t, withBearer("agent-token"))
	head := eventHead(t, rig.database)
	start := subscribeEvents(t, client, "events", new(head+1000))
	if published := relayPublished(rig.served.eventRelay); start != published || start > head {
		t.Fatalf("a since of %d starts after event %d, want the relay's published cursor %d, at or below the log's newest id %d", head+1000, start, published, head)
	}
	renameIssue(t, rig.handler, issue, "Renamed above the head")
	if _, event := eventOfType(t, client, "events", "issue.updated"); !strings.Contains(string(event.Payload), "Renamed above the head") {
		t.Fatalf("the clamped subscription was sent %+v, want the rename", event)
	}
}

func TestTheEventFeedResumesAfterTheEventLogIsResetBeneathTheReader(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Issue", "A spec")
	renameIssue(t, rig.handler, issue.Key, "Renamed before the reset")
	head := eventHead(t, rig.database)
	if _, err := rig.database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}

	client := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, client, "events", new(head)); start >= head {
		t.Fatalf("a since of %d above the reset log's head starts after %d: it was not clamped", head, start)
	}

	renameIssue(t, rig.handler, issue.Key, "Renamed after the reset")
	live := eventHead(t, rig.database)
	if live >= head {
		t.Fatalf("event %d committed after the reset is not below the pre-reset head %d: the reset reused no id, so this test proves nothing", live, head)
	}
	for id := int64(0); id != live; {
		id = nextEventID(t, client, "events")
		if id > live {
			t.Fatalf("event id %d, above the %d committed after the reset", id, live)
		}
	}
}

func TestTheEventFeedMarksARestoreErasedResumeIncompleteEvenPastAHighEvent(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Before restore", "A spec")
	renameIssue(t, rig.handler, issue.Key, "Erased by restore")
	erased := eventHead(t, rig.database)
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from events where id = $1`, erased); err != nil {
		t.Fatalf("erase the post-backup event: %v", err)
	}
	if err := events.RaiseIDs(t.Context(), rig.database.Pool); err != nil {
		t.Fatalf("raise event ids after the restore: %v", err)
	}
	other := createPlainIssue(t, rig.handler, "OTHER")
	head := eventHead(t, rig.database)
	if head <= erased {
		t.Fatalf("post-restore event id %d is not above erased id %d", head, erased)
	}

	client := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEventsStart(t, client, "events", new(erased)); start != liveEventsStart("events", head, false) {
		t.Fatalf("erased resume %d: events_start = %+v, want %+v", erased, start, liveEventsStart("events", head, false))
	}
	renameIssue(t, rig.handler, other, "Live after restore")
	if _, event := eventOfType(t, client, "events", "issue.updated"); !strings.Contains(string(event.Payload), "Live after restore") {
		t.Fatalf("subscription after erased resume received %+v, want the live rename", event)
	}

	zero := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEventsStart(t, zero, "events", new(int64(0))); start != liveEventsStart("events", 0, true) {
		t.Fatalf("zero resume after restore: events_start = %+v, want %+v", start, liveEventsStart("events", 0, true))
	}
}

type gatedStream struct {
	gate   chan struct{}
	frames chan any
}

func newGatedStream() *gatedStream {
	return &gatedStream{gate: make(chan struct{}), frames: make(chan any, 4096)}
}

func (stream *gatedStream) SendWait(ctx context.Context, frame any) error {
	select {
	case <-stream.gate:
	case <-ctx.Done():
		return ctx.Err()
	}
	if queued, ok := frame.(queuedLiveEvent); ok {
		frame = queued.wire
	}
	select {
	case stream.frames <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (stream *gatedStream) Holds(string) bool { return false }

func (stream *gatedStream) next(t *testing.T, what string) any {
	t.Helper()
	return testwait.Receive(t, what, stream.frames)
}

func (stream *gatedStream) feedNext(t *testing.T, database *store.Store, what string) any {
	t.Helper()
	return horizontest.WaitInProcess(t, what, stream.frames, database)
}

func stopOnCleanup(t *testing.T, kind string, running liveSubscription) {
	t.Helper()
	testcleanup.Add(t, func() {
		testwait.Returns(t, "the "+kind+" subscription's goroutine to return once stopped", running.stop)
	})
}

// A subscription the relay drops, because it fell more than the relay holds for one subscriber
// behind, is caught up from the event log when what it missed is within the replay's bounds: it
// sends what its channel still held and what it missed, each event once and in id order, and goes
// on live on the subscription it made instead. The subscription here waits for room as a socket's
// does while its page reads nothing, so it drains nothing of what the relay publishes into it.
func TestARelayDropWithinTheBoundsCatchesTheSubscriptionUp(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := newGatedStream()
	running := served.startEventsSubscription(ctx, stream, "feed", new(int64(0)))
	stopOnCleanup(t, "events", running)
	relay := served.eventRelay
	horizontest.PollInProcess(t, "the subscription subscribes to the relay", database, func() bool { return relaySubscribers(relay) == 1 })

	head := seedEvents(t, database, issue, liveEventsBuffer+10, 0)
	if head > maxLiveReplay {
		t.Fatalf("the backlog of %d events is past the replay's bound of %d", head, maxLiveReplay)
	}
	horizontest.PollInProcess(t, "the relay drops the subscription that fell behind", database, func() bool {
		return relaySubscribers(relay) == 0
	})

	close(stream.gate)
	if start, ok := stream.feedNext(t, database, "feed's events_start").(LiveEventsStart); !ok || start.Sub != "feed" || start.Since != "0" {
		t.Fatalf("first frame = %+v, want feed's events_start from 0", start)
	}
	for last := int64(0); last < head; {
		frame, ok := stream.feedNext(t, database, "feed's events").(LiveEventFrame)
		if !ok {
			t.Fatalf("frame = %+v, want feed's next event rather than its end: what it missed is within the replay's bounds", frame)
		}
		id := mustEventFrameID(t, frame)
		if frame.Sub != "feed" || frame.ID != strconv.FormatInt(id, 10) || id <= last {
			t.Fatalf("event frame %+v after %d, want feed's next", frame, last)
		}
		last = id
	}

	renameIssue(t, handler, issue, "Renamed after the drop")
	frame, ok := stream.feedNext(t, database, "the rename").(LiveEventFrame)
	if !ok || !strings.Contains(string(frame.Event), "Renamed after the drop") {
		t.Fatalf("the caught-up subscription was sent %+v, want the rename committed after the drop", frame)
	}
}

// A subscription the relay drops that missed more than the replay's bound is not caught up: it
// sends what its channel still held and ends with an ended frame (behind) rather than missing
// events in silence, and the page's resubscribe from the last id it applied is served what
// commits next.
func TestARelayDropPastTheBoundsEndsTheSubscriptionAsBehind(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := newGatedStream()
	running := served.startEventsSubscription(ctx, stream, "feed", new(int64(0)))
	stopOnCleanup(t, "events", running)
	relay := served.eventRelay
	horizontest.PollInProcess(t, "the subscription subscribes to the relay", database, func() bool { return relaySubscribers(relay) == 1 })

	seeded := seedEvents(t, database, issue, liveEventsBuffer+maxLiveReplay+2, 0)
	horizontest.PollInProcess(t, "the relay drops the subscription that fell behind", database, func() bool {
		return relaySubscribers(relay) == 0
	})
	horizontest.PollInProcess(t, "the relay publishes the whole backlog", database, func() bool {
		return relayPublished(relay) >= seeded
	})

	close(stream.gate)
	if start, ok := stream.feedNext(t, database, "feed's events_start").(LiveEventsStart); !ok || start.Sub != "feed" || start.Since != "0" {
		t.Fatalf("first frame = %+v, want feed's events_start from 0", start)
	}
	var last int64
	for ended := false; !ended; {
		switch frame := stream.feedNext(t, database, "the end of feed").(type) {
		case LiveEventFrame:
			id := mustEventFrameID(t, frame)
			if frame.Sub != "feed" || frame.ID != strconv.FormatInt(id, 10) || id <= last {
				t.Fatalf("event frame %+v after %d, want feed's next", frame, last)
			}
			last = id
		case LiveEnded:
			if frame.Sub != "feed" || frame.Reason != "behind" {
				t.Fatalf("ended = %+v, want feed's, behind", frame)
			}
			ended = true
		default:
			t.Fatalf("frame = %+v, want feed's events and then its end", frame)
		}
	}
	if head := eventHead(t, database); last >= head {
		t.Fatalf("the subscription sent through %d before it ended, want less than the head %d it could not catch up to", last, head)
	}
	testwait.Receive(t, "the dropped subscription's goroutine to return after its end", running.(*runningSubscription).done)

	again := newGatedStream()
	close(again.gate)
	resubscribed := served.startEventsSubscription(ctx, again, "feed", new(last))
	stopOnCleanup(t, "resubscribed events", resubscribed)
	start, ok := again.feedNext(t, database, "the resubscribe's events_start").(LiveEventsStart)
	if since, err := strconv.ParseInt(start.Since, 10, 64); !ok || err != nil || since < last || start.ReplayComplete {
		t.Fatalf("the resubscribe's first frame = %+v, want its events_start at or above %d, not complete", start, last)
	}
	renameIssue(t, handler, issue, "Renamed after the drop")
	frame, ok := again.feedNext(t, database, "the rename").(LiveEventFrame)
	if !ok || !strings.Contains(string(frame.Event), "Renamed after the drop") {
		t.Fatalf("the resubscribe was sent %+v, want the rename committed after the drop", frame)
	}
}

// A subscription whose read fails (here, a database that no longer answers) ends with an ended
// frame (behind), so its page subscribes again, rather than going silent; and it waits the relay's
// retry on the server's clock first, so a read that keeps failing is asked again at that pace
// rather than as fast as the page can resubscribe. Before it waits it warns that it could not read,
// and the row requires that warning: it carries the read's error, and the page is told only that
// the feed is behind, so it is the server's one record of why the feed ended.
func TestAnEventsSubscriptionWhoseReadFailsEndsAsBehind(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	records := &logtest.Recorder{}
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{clock: fake, logger: slog.New(records)})
	testwait.Returns(t, "every connection of the server's pool to come back, so the pool closes", database.Pool.Close)
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := newGatedStream()
	close(stream.gate)
	retry := fake.Now().Add(eventRelayRetry)
	running := served.startEventsSubscription(ctx, stream, "feed", nil)
	stopOnCleanup(t, "events", running)
	fake.AwaitArmedAt(t, "the failed subscription's retry", retry)
	if queued := len(stream.frames); queued != 0 {
		t.Fatalf("the subscription whose read failed sent %d frames before its retry", queued)
	}
	if !slices.ContainsFunc(records.Records(), func(record slog.Record) bool {
		return strings.HasPrefix(record.Message, "dispatch: an events subscription could not ")
	}) {
		t.Fatal("the subscription whose read failed logged no warning that it could not read")
	}
	fake.Set(retry)
	ended, ok := stream.next(t, "feed's end").(LiveEnded)
	if !ok || ended.Sub != "feed" || ended.Reason != "behind" {
		t.Fatalf("the first frame of a subscription whose read failed = %+v, want its end, behind", ended)
	}
}

// An event that commits between a subscription's relay subscription and its catch-up read is
// above the cursor the relay had published through when the subscription began (published), so
// the relay publishes it into the subscription's channel, and the catch-up, which reads only
// (since, published] (replayThrough), leaves it out: the page is sent it once. A catch-up that read
// past published would send it, and the relay would send it again. The case is built on every run:
// the subscription's catch-up read is held on its own goroutine before pgx sends it
// (catchUpHold, on the server's pool), after the subscription has subscribed to the relay and read
// the log's head, and the test commits the rename and only then lets the read go.
func TestAnEventCommittedDuringTheCatchUpIsSentOnce(t *testing.T) {
	t.Parallel()
	hold := newCatchUpHold(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: hold})
	issue := createPlainIssue(t, handler, "TEST")
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := newGatedStream()
	close(stream.gate)
	running := served.startEventsSubscription(context.WithValue(ctx, catchUpOfTheTest{}, true), stream, "feed", new(int64(0)))
	stopOnCleanup(t, "events", running)
	testwait.Receive(t, "the subscription's catch-up read to be held before it is sent, after its relay subscription", hold.held)
	if subscribers := relaySubscribers(served.eventRelay); subscribers != 1 {
		t.Fatalf("the relay holds %d subscriptions as the catch-up read is held, want the subscription's own", subscribers)
	}

	renameIssue(t, handler, issue, "Renamed during the catch-up")
	head := eventHead(t, database)
	hold.release()
	if start, ok := stream.feedNext(t, database, "feed's events_start").(LiveEventsStart); !ok || start.Since != "0" {
		t.Fatalf("first frame = %+v, want feed's events_start from 0", start)
	}
	seen := map[int64]bool{}
	for last := int64(0); last < head; {
		frame, ok := stream.feedNext(t, database, "feed's events").(LiveEventFrame)
		if !ok {
			t.Fatalf("frame = %+v, want feed's next event", frame)
		}
		id := mustEventFrameID(t, frame)
		if seen[id] {
			t.Fatalf("event %d was sent twice: the commit during the catch-up reached the page on both paths", id)
		}
		seen[id] = true
		last = max(last, id)
	}
	renameIssue(t, handler, issue, "Renamed after the catch-up")
	frame, ok := stream.feedNext(t, database, "the commit after the catch-up").(LiveEventFrame)
	if !ok {
		t.Fatalf("frame = %+v, want the event of the commit after the catch-up", frame)
	}
	if id := mustEventFrameID(t, frame); id <= head {
		t.Fatalf("the subscription sent event %d after the catch-up reached the head %d", id, head)
	}
}

type catchUpOfTheTest struct{}

type catchUpHold struct {
	held    chan struct{}
	release func()
	gone    chan struct{}
	taken   atomic.Bool
}

func newCatchUpHold(t *testing.T) *catchUpHold {
	gone := make(chan struct{})
	h := &catchUpHold{held: make(chan struct{}), gone: gone, release: sync.OnceFunc(func() { close(gone) })}
	testcleanup.Add(t, h.release)
	return h
}

func (h *catchUpHold) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(catchUpOfTheTest{}) == nil || !strings.HasPrefix(data.SQL, eventSelect) || !h.taken.CompareAndSwap(false, true) {
		return ctx
	}
	close(h.held)
	select {
	case <-h.gone:
	case <-ctx.Done():
	}
	return ctx
}

func (h *catchUpHold) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// An unsubscribe or a replacement stops the subscription while its socket stays open: its
// goroutine returns and leaves the relay, and nothing more of it reaches the page.
func TestAStoppedEventsSubscriptionLeavesTheRelayWhileItsSocketStaysOpen(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	relay := rig.served.eventRelay
	client := rig.dial(t, withBearer("agent-token"))

	subscribeEvents(t, client, "feed", nil)
	subscribeEvents(t, client, "feed", nil)
	testwait.Until(t, "the replaced subscription leaves the relay", func() (int, bool) {
		n := relaySubscribers(relay)
		return n, n == 1
	})

	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "feed"})
	testwait.Until(t, "the unsubscribed subscription leaves the relay", func() (int, bool) {
		n := relaySubscribers(relay)
		return n, n == 0
	})
	renameIssue(t, rig.handler, issue, "Renamed after the unsubscribe")
	subscribeEvents(t, client, "after", nil)
	if subscribers := relaySubscribers(relay); subscribers != 1 {
		t.Fatalf("the relay holds %d subscriptions once after started, want after's alone: a stopped feed joined the relay again", subscribers)
	}
	if !client.open() {
		t.Fatalf("the socket ended: %v", client.err)
	}
}

// An events view names its kind and nothing else, and its resume a decimal event id; anything else
// is refused and starts nothing.
func TestAnEventsViewNamesOnlyItsKindAndItsSinceIsAnEventID(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	preset, query, at, session := 7, "repo=acme/widgets", "2026-10-14T09:00:00Z", "6f1c5b1e-8a3c-4b7e-9a51-0d2f3c4b5a69"
	for _, test := range []struct {
		name  string
		frame LiveSubscribe
	}{
		{"a window", liveSubscribe("a", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: liveEventsView, Window: &DeliveryLiveWindow{Preset: &preset}}}, "")},
		{"a query", liveSubscribe("b", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: liveEventsView, Query: &query}}, "")},
		{"an at", liveSubscribe("c", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: liveEventsView, At: &at}}, "")},
		{"a session", liveSubscribe("d", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: liveEventsView}, SessionID: &session}, "")},
		{"a since that is not a number", liveSubscribe("e", eventsView(), `{"since":"seven"}`)},
		{"a negative since", liveSubscribe("f", eventsView(), `{"since":"-1"}`)},
		{"an empty since", liveSubscribe("g", eventsView(), `{"since":""}`)},
	} {
		client.send(t, test.frame)
		client.refusal(t, test.frame.Sub, "INVALID_FRAME")
	}
	if !client.open() {
		t.Fatalf("after every refused events view: the socket ended (%v)", client.err)
	}
	relay := rig.served.eventRelay
	relay.mu.Lock()
	starting := relay.starting != nil
	relay.mu.Unlock()
	if starting {
		t.Fatal("the relay is starting a generation after every events view was refused")
	}
	if subscribers := relaySubscribers(relay); subscribers != 0 {
		t.Fatalf("the relay holds %d subscriptions after every events view was refused", subscribers)
	}
	if start := subscribeEvents(t, client, "h", new(int64(0))); start != 0 {
		t.Fatalf("an events view resuming from 0 starts after %d", start)
	}
	if subscribers := relaySubscribers(relay); subscribers != 1 {
		t.Fatalf("the relay holds %d subscriptions after h started, want 1", subscribers)
	}
	subscribeEvents(t, client, "i", nil)
	if subscribers := relaySubscribers(relay); subscribers != 2 {
		t.Fatalf("the relay holds %d subscriptions after i started, want 2", subscribers)
	}
}

const liveFixtureEventBody = "**Ship it** on Friday."

func liveFixtureEvent() model.Event {
	return model.Event{
		ID:        42,
		IssueKey:  new("ACME-1"),
		Project:   "ACME",
		Seq:       7,
		Type:      "comment.created",
		Actor:     model.Actor{Kind: "user", ID: "octocat@example.com"},
		Notify:    true,
		CreatedAt: time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC),
		Payload:   json.RawMessage(`{"id":"3f2b1c8e-5a44-4a1e-9c6f-0a1b2c3d4e5f","body":"` + liveFixtureEventBody + `"}`),
	}
}

const liveFixtureBlockID = "1f1d4c7a-0b4e-4f1f-9f2b-6d0f0c0a0b01"

func liveFixtureEventFrame(t *testing.T) LiveEventFrame {
	t.Helper()
	pmdoc.SetBlockIDGenerator(func() string { return liveFixtureBlockID })
	defer pmdoc.SetBlockIDGenerator(nil)
	event := liveFixtureEvent()
	encoded, err := encodeLiveEvent(event)
	if err != nil {
		t.Fatalf("encode the event frame: %v", err)
	}
	return liveEventFrame("events-1", relayedEvent{Event: event, Encoded: encoded})
}

// Every /ws/live event frame carries the display trees of the stored text its payload holds, in
// the envelope's own `trees` map keyed by the payload field's path: a browser can set no header
// on a socket, so the frame never waits to be asked. The tree is the one ReadForDisplay makes of
// that text.
//
//nolint:paralleltest // it sets pmdoc's block ID generator for the whole process (pmdoc.SetBlockIDGenerator in liveFixtureEventFrame).
func TestALiveEventFrameCarriesItsTrees(t *testing.T) {
	frame := liveFixtureEventFrame(t)
	var carried struct {
		Trees map[string]json.RawMessage `json:"trees"`
	}
	if err := json.Unmarshal(frame.Event, &carried); err != nil {
		t.Fatalf("decode the frame's event: %v", err)
	}
	tree, held := carried.Trees["payload.body"]
	if !held {
		t.Fatalf("the frame carries trees %v, want one at payload.body", carried.Trees)
	}
	want := pmdoc.DisplayJSON(liveFixtureEventBody, pmdoc.DisplayLatest)
	if !bytes.Equal(tree, want) {
		t.Errorf("payload.body tree\n\t%s\nwant ReadForDisplay's\n\t%s", tree, want)
	}
	if len(carried.Trees) != 1 {
		t.Errorf("the frame carries %d trees, want only the body's", len(carried.Trees))
	}
}

// An event frame's event is byte for byte the event's own encoding (json.Marshal of the event the
// log reads back, its display trees among them), so a page reads every event as it always has;
// the socket's writer keeps those bytes.
func TestAnEventFrameCarriesTheEventsOwnBytes(t *testing.T) {
	t.Parallel()
	event := liveFixtureEvent()
	sent := event
	sent.Trees = eventDisplayTrees(event)
	encoded, err := json.Marshal(sent)
	if err != nil {
		t.Fatalf("encode the event: %v", err)
	}
	frame := liveEventFrame("events-1", relayedEvent{Event: event, Encoded: encoded})
	if frame.Type != "event" || frame.Sub != "events-1" || frame.ID != "42" {
		t.Fatalf("frame = %+v, want events-1's event 42", frame)
	}
	if !bytes.Equal(frame.Event, encoded) {
		t.Fatalf("the frame's event\n\t%s\ndiffers from the event's own encoding\n\t%s", frame.Event, encoded)
	}
	written, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode the frame as the socket's writer does: %v", err)
	}
	if !bytes.Contains(written, encoded) {
		t.Fatalf("the socket writes\n\t%s\nwhich does not carry the event's bytes\n\t%s", written, encoded)
	}
}

func TestGitHubHeadNoticesAreCoalescedLiveAndScopedToLinkedIssues(t *testing.T) {
	t.Parallel()
	const baseRepo, forkRepo = "acme/widgets", "fork/widgets"
	head := strings.Repeat("a", 40)
	clock := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{clock: clock, liveSocketClock: clocktest.Held(), relay: true}, nil)
	db := rig.database
	privateIssue := createPlainIssue(t, rig.handler, "PRIV")
	publicIssue := createPlainIssue(t, rig.handler, "OPEN")
	seedExec(t, db, "restrict the private issue", `
		update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedExec(t, db, "three pulls with the same fork head, two linked", `
		insert into pull_request_heads
		    (repo, number, head_sha, head_ref, base_ref, state, event_at, issue_key, read_via)
		values
		    ($1, 7, $3, 'work', 'main', 'open', now(), $4, $2),
		    ($1, 8, $3, 'work', 'main', 'open', now(), null, $2),
		    ($1, 9, $3, 'work', 'main', 'open', now(), null, $2)`,
		baseRepo, forkRepo, head, privateIssue)
	seedExec(t, db, "link the public issue to pull eight", `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/acme/widgets/pull/8', 'github_pr')`, publicIssue)

	alice := rig.dialBuild(t, "dev", asUser("alice")).servedBy(db)
	bob := rig.dialBuild(t, "dev", asUser("bob")).servedBy(db)
	before := subscribeEvents(t, alice, "alice", nil)
	subscribeEvents(t, bob, "bob", nil)
	want := func(client *socketClient, sub string, number int, state string) {
		t.Helper()
		frame := eventFeedFrame(t, client, "a GitHub head notice")
		expected := LiveGitHubHeadChanged{Type: "github_head_changed", Sub: sub, Repo: baseRepo, Number: number, Head: head, State: state}
		if frame != expected {
			t.Fatalf("frame for %s = %+v, want %+v", sub, frame, expected)
		}
	}
	flush := func(repo string, number int) {
		t.Helper()
		notices := rig.served.githubHeadNotices
		horizontest.PollInProcess(t, "the GitHub notice reaches the listener", db, func() bool {
			notices.mu.Lock()
			defer notices.mu.Unlock()
			batch := notices.queued[githubHeadKey{repo: repo, head: head}]
			return batch != nil && slices.Contains(batch.pulls, number)
		})
		clock.Advance(githubHeadNoticeWait)
	}

	seedExec(t, db, "the first CI generation and its repository ID alias", `
		insert into ci_head_evidence (repo, head_sha, generation)
		values ($1, $2, 1), ('id:123', $2, 1)`, forkRepo, head)
	for _, generation := range []int{2, 3} {
		seedExec(t, db, "another CI generation before the notice flushes", `
			update ci_head_evidence set generation = $3 where repo = $1 and head_sha = $2`,
			forkRepo, head, generation)
	}
	const marker = 99
	seedExec(t, db, "mark the end of the CI notice batch", `
		select pg_notify('dispatch_github_head_changed',
		    json_build_object('repo', $1::text, 'head', $2::text, 'number', $3::int)::text)`,
		forkRepo, head, marker)
	flush(forkRepo, marker)
	want(alice, "alice", 7, "")
	want(alice, "alice", 8, "")
	want(bob, "bob", 8, "")
	if got := eventHead(t, db); got != before {
		t.Fatalf("CI notices wrote event ids through %d, want the same head %d", got, before)
	}

	for _, state := range []string{"closed", "open", "closed"} {
		seedExec(t, db, "the pull's close or reopen", `
			update pull_request_heads set state = $3, event_at = event_at + interval '1 second'
			where repo = $1 and head_sha = $2 and number = 7`, baseRepo, head, state)
		flush(baseRepo, 7)
		want(alice, "alice", 7, state)
	}
}

func TestGitHubCINoticesTrackTheVerdictAndTheFirstWholeRecord(t *testing.T) {
	t.Parallel()
	const repo = "acme/verdict"
	head := strings.Repeat("e", 40)
	rig := newLiveSocketRig(t, testServerOptions{clock: clocktest.Held(), relay: true}, nil)
	db := rig.database
	issue := createPlainIssue(t, rig.handler, "OPEN")
	notices := rig.served.githubHeadNotices
	feed, unsubscribe := notices.subscribe()
	defer unsubscribe()
	key := githubHeadKey{repo, head}
	seedExec(t, db, "a linked pull", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, issue_key)
		values ($1, 7, $2, 'work', 'main', 'open', now(), $3)`, repo, head, issue)
	horizontest.PollInProcess(t, "the pull notice reaches the listener", db, func() bool {
		notices.mu.Lock()
		defer notices.mu.Unlock()
		batch := notices.queued[key]
		return batch != nil && len(batch.pulls) == 1
	})
	notices.flush(key)
	testwait.Receive(t, "the linked pull notice", feed)
	check := func(want, whole bool) {
		t.Helper()
		horizontest.PollInProcess(t, "the CI notice reaches the listener", db, func() bool {
			notices.mu.Lock()
			defer notices.mu.Unlock()
			batch := notices.queued[key]
			return batch != nil && batch.ci
		})
		notices.flush(key)
		select {
		case frames := <-feed:
			if !want || len(frames) != 1 || frames[0].frame.Head != head ||
				(frames[0].frame.Whole != nil && *frames[0].frame.Whole) != whole {
				t.Errorf("got frames %+v, wanted one: %t", frames, want)
			}
		default:
			if want {
				t.Error("the changed CI verdict or newly whole record sent no frame")
			}
		}
	}
	writer := cieventstest.New(t, db.Pool)
	run := cieventstest.Run{Repo: repo, SHA: head, Name: "build", ID: 11, SuiteID: 12, Status: "in_progress"}
	writer.Runs(run)
	check(true, false)
	pending := run
	pending.Name, pending.ID = "lint", 13
	writer.Runs(pending)
	check(false, false)
	run.Status, run.Conclusion = "completed", "failure"
	writer.Runs(run)
	check(true, false)
	pending.Status, pending.Conclusion = "completed", "success"
	writer.Runs(pending)
	check(false, false)
	writer.Suite(cieventstest.Suite{Repo: repo, SHA: head, ID: 12, Count: 2})
	check(true, true)

	seedExec(t, db, "the same pull closes", `
		update pull_request_heads set state = 'closed', event_at = now()
		where repo = $1 and number = 7`, repo)
	writer.Runs(cieventstest.Run{
		Repo: repo, SHA: head, Name: "new suite", ID: 21, SuiteID: 22, Status: "in_progress",
	})
	horizontest.PollInProcess(t, "the state and CI changes share a batch", db, func() bool {
		notices.mu.Lock()
		defer notices.mu.Unlock()
		batch := notices.queued[key]
		return batch != nil && batch.ci && len(batch.pulls) == 1
	})
	notices.flush(key)
	frames := testwait.Receive(t, "the combined state and CI notice", feed)
	if len(frames) != 1 || frames[0].frame.State != "closed" {
		t.Fatalf("got frames %+v, want one with state closed", frames)
	}
	wire, err := json.Marshal(frames[0].frame)
	if err != nil {
		t.Fatalf("encode the combined notice: %v", err)
	}
	if !bytes.Contains(wire, []byte(`"whole":false`)) {
		t.Errorf("the combined notice %s must say the record is now incomplete", wire)
	}
}

func TestGitHubHeadNoticesFindThePullAddressTheCardAccepts(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const url = "https://github.com/" + repo + "/pull/7"
	head := strings.Repeat("b", 40)
	rig := newLiveSocketRig(t, testServerOptions{relay: true}, nil)
	db := rig.database
	issue := createPlainIssue(t, rig.handler, "OPEN")
	seedExec(t, db, "a pull linked only from its external URL", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at)
		values ($1, 7, $2, 'work', 'main', 'open', now())`, repo, head)
	seedExec(t, db, "the external link", `insert into issue_external_links (issue_key, url, kind)
		values ($1, $2, 'github_pr')`, issue, url)
	for _, address := range []string{
		url,
		url + "/",
		"https://github.com/Acme/WidGets/pull/7",
		url + "?tab=checks",
		url + "/#discussion",
	} {
		t.Run(address, func(t *testing.T) {
			seedExec(t, db, "write the link as a reader supplied it", `
				update issue_external_links set url = $2 where issue_key = $1`, issue, address)
			for _, batch := range []githubHeadBatch{{ci: true}, {pulls: []int{7}}} {
				heads, err := rig.served.linkedGitHubHeads(t.Context(), githubHeadKey{repo, head}, batch)
				if err != nil || len(heads) != 1 || heads[0].frame.Number != 7 || heads[0].frame.Head != head {
					t.Errorf("lookup of %s with %+v returned %+v, %v, want one frame for pull seven at %s", address, batch, heads, err, head)
				}
			}
		})
	}
}

func TestAClosingPullStillReceivesAChangedCIVerdict(t *testing.T) {
	t.Parallel()
	const repo = "acme/post-merge-ci"
	head := strings.Repeat("c", 40)
	rig := newLiveSocketRig(t, testServerOptions{clock: clocktest.Held(), relay: true}, nil)
	db := rig.database
	issue := createPlainIssue(t, rig.handler, "OPEN")
	notices := rig.served.githubHeadNotices
	feed, unsubscribe := notices.subscribe()
	defer unsubscribe()
	key := githubHeadKey{repo, head}
	seedExec(t, db, "the linked pull has already merged", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, issue_key)
		values ($1, 7, $2, 'work', 'main', 'merged', now(), $3),
		       ($1, 8, $2, 'work', 'main', 'closed', now(), $3)`, repo, head, issue)
	horizontest.PollInProcess(t, "both pull notices reach the listener", db, func() bool {
		notices.mu.Lock()
		defer notices.mu.Unlock()
		batch := notices.queued[key]
		return batch != nil && len(batch.pulls) == 2
	})
	notices.flush(key)
	if frames := testwait.Receive(t, "both pull-state frames", feed); len(frames) != 2 {
		t.Fatalf("got %+v, want both numbered state notices before the CI write", frames)
	}
	cieventstest.New(t, db.Pool).Head(cieventstest.Run{
		Repo: repo, SHA: head, Name: "late check", ID: 11, SuiteID: 12, Conclusion: "failure",
	})
	horizontest.PollInProcess(t, "the late CI notice reaches the listener", db, func() bool {
		notices.mu.Lock()
		defer notices.mu.Unlock()
		batch := notices.queued[key]
		return batch != nil && batch.ci
	})
	notices.flush(key)
	select {
	case frames := <-feed:
		if len(frames) != 2 || frames[0].frame.Number != 7 || frames[1].frame.Number != 8 {
			t.Errorf("got %+v, want CI notices for the linked merged and closed pulls", frames)
		}
	default:
		t.Error("the check finished after merge and Dispatch sent neither linked pull a CI notice")
	}
}

func TestGitHubNoticeGapsEndTheLiveFeed(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"the listener reconnects", "access changes before delivery", "the linked-head lookup fails", "the CI verdict lookup fails"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var sql string
			switch name {
			case "the linked-head lookup fails":
				sql = "with spellings as materialized"
			case "the CI verdict lookup fails":
				sql = "from ci_check_runs where lower(repo) = lower($1) and head_sha = $2"
			}
			probe := &failedGitHubNoticeLookup{sql: sql}
			options := testServerOptions{relay: true, clock: clocktest.Held()}
			if sql != "" {
				options.store = storetest.TracedStore(t, storetest.Open(t), probe)
			}
			rig := newLiveSocketRig(t, options, nil)
			const repo = "acme/verdict"
			head := strings.Repeat("e", 40)
			if name == "the CI verdict lookup fails" {
				issue := createPlainIssue(t, rig.handler, "OPEN")
				seedExec(t, rig.database, "link one pull on the head", `
					insert into pull_request_heads
						(repo, number, head_sha, head_ref, base_ref, state, event_at, issue_key)
					values ($1, 7, $2, 'work', 'main', 'open', now(), $3)`, repo, head, issue)
			}
			client := rig.dialBuild(t, "dev", asUser("alice")).servedBy(rig.database)
			subscribeEvents(t, client, "feed", nil)
			notices := rig.served.githubHeadNotices
			switch name {
			case "the listener reconnects":
				notices.reset()
			case "the linked-head lookup fails":
				head := strings.Repeat("a", 40)
				notices.changed(`{"repo":"acme/widgets","head":"` + head + `"}`)
				notices.flush(githubHeadKey{"acme/widgets", head})
				if !probe.failed.Load() {
					t.Fatal("the failed lookup control was not reached")
				}
			case "the CI verdict lookup fails":
				notices.changed(`{"repo":"` + repo + `","head":"` + head + `"}`)
				notices.flush(githubHeadKey{repo, head})
				if !probe.failed.Load() {
					t.Fatal("the failed CI verdict control was not reached")
				}
			case "access changes before delivery":
				epoch := rig.served.socketAccess.Epoch()
				rig.served.socketAccess.Invalidate()
				notices.mu.Lock()
				for feed := range notices.feeds {
					feed <- []visibleGitHubHead{{epoch: epoch}}
				}
				notices.mu.Unlock()
			}
			frame := eventFeedFrame(t, client, "the feed to end after the notice gap")
			if frame != (LiveEnded{Type: "ended", Sub: "feed", Reason: "behind"}) {
				t.Fatalf("got %+v, want the feed to end behind", frame)
			}
			subscribeEvents(t, client, "feed", new(int64))
		})
	}
}

type failedGitHubNoticeLookup struct {
	sql    string
	failed atomic.Bool
}

func (p *failedGitHubNoticeLookup) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if p.sql == "" || !strings.Contains(data.SQL, p.sql) {
		return ctx
	}
	p.failed.Store(true)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	return stopped
}

func (*failedGitHubNoticeLookup) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
