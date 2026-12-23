package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// The event feed stands behind the event horizon: a subscription's events_start is the last thing
// it sends, once the relay's first cursor has awaited the horizon (firstRelayCursor), and the relay
// sends an event only once the horizon has passed its id. An event write of the server's
// database holds the horizon back until it ends, so a frame of the feed is as late as the longest
// event write open there, a test fixture's or a loaded server's own, and no clock bounds the wait
// for one: it reads the database's oldest event writer itself, and only a hold of the server's own
// database past horizontest.OwnHoldBound or the drain before the run's deadline ends it
// (internal/dispatch/horizontest).

// eventFeedFrame is the next frame but a heartbeat client is sent, which what names: a frame of
// the event feed, so the wait for it is the horizon's (horizontest.WaitInProcess), on the store of
// client's server.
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

// eventFeedEvent is client's next frame but a heartbeat, which must be one of sub's events.
func eventFeedEvent(t *testing.T, client *socketClient, sub string) LiveEventFrame {
	t.Helper()
	frame := eventFeedFrame(t, client, "an event of "+sub)
	event, ok := frame.(LiveEventFrame)
	if !ok || event.Sub != sub {
		t.Fatalf("frame = %+v, want an event of %s", frame, sub)
	}
	return event
}

// servedBy names database as the one the server behind c reads, for a wait on its event feed: a
// socket a rig opens names the rig's, and one dialled to another process names that process's.
func (c *socketClient) servedBy(database *store.Store) *socketClient {
	c.database = database
	return c
}

// eventHead is the newest committed event id: what a page resuming now would name as its since.
func eventHead(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&head); err != nil {
		t.Fatalf("read the event log's head: %v", err)
	}
	return head
}

// subscribeEvents subscribes client to the event feed under sub, resuming after since when it is
// not nil, and answers the id the subscription's events_start names: the one it starts after.
func subscribeEvents(t *testing.T, client *socketClient, sub string, since *int64) int64 {
	t.Helper()
	sendEventsSubscribe(t, client, sub, since)
	return eventsStartID(t, client, sub)
}

// subscribeEventsStart subscribes client to the event feed under sub, resuming after since when it
// is not nil, and answers the subscription's events_start frame.
func subscribeEventsStart(t *testing.T, client *socketClient, sub string, since *int64) LiveEventsStart {
	t.Helper()
	sendEventsSubscribe(t, client, sub, since)
	return eventsStart(t, client, sub)
}

// sendEventsSubscribe sends client's subscribe frame for sub, resuming after since when it is not
// nil, and reads nothing: a test of what the socket sends before the events_start arrives -- which
// waits for the relay subscription the feed hands over at (feedEvents) -- reads the frames itself.
func sendEventsSubscribe(t *testing.T, client *socketClient, sub string, since *int64) {
	t.Helper()
	resume := ""
	if since != nil {
		resume = `{"since":"` + strconv.FormatInt(*since, 10) + `"}`
	}
	client.send(t, liveSubscribe(sub, eventsView(), resume))
}

// eventsStart reads sub's events_start, the frame its subscription opens with.
func eventsStart(t *testing.T, client *socketClient, sub string) LiveEventsStart {
	t.Helper()
	frame := eventFeedFrame(t, client, "the events_start of "+sub)
	start, ok := frame.(LiveEventsStart)
	if !ok || start.Sub != sub {
		t.Fatalf("the first frame of %s = %+v, want its events_start", sub, frame)
	}
	return start
}

// eventsStartID is the id sub's events_start names: the event its subscription starts after.
func eventsStartID(t *testing.T, client *socketClient, sub string) int64 {
	t.Helper()
	start := eventsStart(t, client, sub)
	id, err := strconv.ParseInt(start.Since, 10, 64)
	if err != nil {
		t.Fatalf("events_start.since = %q, not a decimal event id: %v", start.Since, err)
	}
	return id
}

// feedEvent is what a test reads of the event an event frame carries.
type feedEvent struct {
	ID       int64           `json:"id"`
	IssueKey *string         `json:"issue_key"`
	Type     string          `json:"type"`
	Payload  json.RawMessage `json:"payload"`
}

// nextEvent reads sub's next frame, which must be one of its events, and answers it with the event
// it carries, whose id must be the one the frame names.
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

// nextEventID is the id of sub's next event.
func nextEventID(t *testing.T, client *socketClient, sub string) int64 {
	t.Helper()
	_, event := nextEvent(t, client, sub)
	return event.ID
}

// eventOfType reads sub's events until one is of eventType.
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

// renameIssue retitles key as alice, failing the test unless the API answers 200.
func renameIssue(t *testing.T, handler http.Handler, key, title string) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{
		"title": title,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("rename %s to %q: status=%d body=%s", key, title, response.Code, response.Body.String())
	}
}

// seedEvents writes count events of key's straight into the log in one statement, a backlog to
// replay, each payload padded with pad bytes, moves the issue's sequence past them so the API's
// next write on it appends after them, and answers the log's head after them.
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

// createPlainIssue creates project and an issue in it with no spec, as alice, and answers the
// issue's key: two events, project.created and issue.created, and no document to settle.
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

	// A page resuming after the second event, on a socket of its own, is sent the third.
	resumed := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, resumed, "events", new(int64(2))); start != 2 {
		t.Fatalf("the resumed subscription's events_start.since = %d, want 2", start)
	}
	if _, event := nextEvent(t, resumed, "events"); event.ID != 3 || event.Type != "issue.updated" {
		t.Fatalf("resumed replay = %+v, want event 3, the issue.updated", event)
	}
}

func TestTheGlobalEventFeedOmitsControllerCopiesAndTheirReceipts(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	live := rig.dial(t, withBearer("agent-token"))
	after := subscribeEvents(t, live, "live", nil)
	seedExec(t, rig.database, "controller feed and its undelivered record", `
		insert into events (project_key, seq, type, actor, payload, notify) values
			('TEST', 100, 'controller.feed', '{"kind":"system","id":"controller-feed"}',
			 '{"project":"TEST","text":"Controller audience only"}', true),
			('TEST', 101, 'role.undelivered', '{"kind":"system","id":"outbox"}',
			 '{"event_type":"controller.feed","role":"legion-test-controller"}', false)`)
	renameIssue(t, rig.handler, issue, "Visible after the controller copies")
	replay := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, replay, "replay", &after)
	for sub, socket := range map[string]*socketClient{"live": live, "replay": replay} {
		if _, event := nextEvent(t, socket, sub); event.Type != "issue.updated" {
			t.Errorf("%s sent %s ahead of the visible issue update", sub, event.Type)
		}
	}
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/events/log?after="+strconv.FormatInt(after, 10), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read global log: %d %s", response.Code, response.Body.String())
	}
	page := decodeBody[[]feedEvent](t, response)
	if len(page) != 1 || page[0].Type != "issue.updated" {
		t.Errorf("global log = %+v, want only the issue update", page)
	}
	response = dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/events?after="+strconv.FormatInt(after, 10), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read v2 global log: %d %s", response.Code, response.Body.String())
	}
	pageV2 := decodeBody[logPage[feedEvent]](t, response)
	if len(pageV2.Items) != 1 || pageV2.Items[0].Type != "issue.updated" {
		t.Errorf("v2 global log = %+v, want only the issue update", pageV2.Items)
	}
}

func TestTheGlobalEventFeedHidesControllerReceiptsBySourceTypeAlone(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	createPlainIssue(t, rig.handler, "TEST")
	live := rig.dial(t, withBearer("agent-token"))
	after := subscribeEvents(t, live, "live", nil)
	waitThroughHead := func() int64 {
		t.Helper()
		head := eventHead(t, rig.database)
		testwait.Until(t, "the relay to advance through the committed receipt", func() (int64, bool) {
			published := relayPublished(rig.served.eventRelay)
			return published, published >= head
		})
		return head
	}
	seedExec(t, rig.database, "controller receipt with an unreadable keep count", `
		insert into events (project_key, seq, type, actor, payload, notify) values
			('TEST', 100, 'role.undelivered', '{"kind":"system","id":"outbox"}',
			 '{"event_type":"controller.feed","role":"legion-test-controller","keeps":"3"}', false)`)
	waitThroughHead()
	seedExec(t, rig.database, "ordinary receipt with an unreadable keep count", `
		insert into events (project_key, seq, type, actor, payload, notify) values
			('TEST', 101, 'role.undelivered', '{"kind":"system","id":"outbox"}',
			 '{"event_type":"ask.answered","role":"reviewer","keeps":"3"}', false)`)
	want := waitThroughHead()
	replay := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, replay, "replay", &after)
	for sub, socket := range map[string]*socketClient{"live": live, "replay": replay} {
		if _, event := nextEvent(t, socket, sub); event.ID != want || event.Type != "role.undelivered" {
			t.Errorf("%s sent event %d (%s): want only ordinary receipt %d", sub, event.ID, event.Type, want)
		}
	}
	for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, path+"?after="+strconv.FormatInt(after, 10), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s status: %d %s", path, response.Code, response.Body.String())
		}
		var page []feedEvent
		if path == "/api/v1/events/log" {
			page = decodeBody[[]feedEvent](t, response)
		} else {
			page = decodeBody[logPage[feedEvent]](t, response).Items
		}
		if len(page) != 1 || page[0].ID != want || page[0].Type != "role.undelivered" {
			t.Errorf("%s returned %+v: want only ordinary receipt %d", path, page, want)
		}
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
	// The same subscription is still open afterwards: the live events reach it, each once.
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
			// What follows is live, above the head: nothing of the backlog comes after.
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
	// This subscription starts the relay before A opens. A relay starting while A is open takes its
	// first cursor under a horizon proven after the call, which waits for A to end, and the resuming
	// subscriptions below would be sent nothing while A is open for that reason alone.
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
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	// The relay's coalescing window and its listener run on this clock, which stands still while the
	// second subscription opens, so the relay is guaranteed to stand behind that subscription's
	// since on every run without waiting out a real second.
	fake := newRelayClock(t, rig.served.eventRelay)
	issue := createPlainIssue(t, rig.handler, "TEST")

	// The first subscription starts the relay, whose cursor stops at what has committed by now.
	subscribeEvents(t, rig.dial(t, withBearer("agent-token")), "cold", nil)
	renameIssue(t, rig.handler, issue, "Renamed")
	since := eventHead(t, rig.database)

	// This subscription's catch-up covers everything through since, which the relay has not read up
	// to yet: what the relay publishes next is this subscription's own backlog.
	client := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, client, "resumed", new(since)); start != since {
		t.Fatalf("events_start.since = %d, want the %d the page resumed from", start, since)
	}
	if published := relayPublished(rig.served.eventRelay); published >= since {
		t.Fatalf("the relay published through %d while its clock stood still (since %d): the relay-behind case was not built", published, since)
	}
	renameIssue(t, rig.handler, issue, "Renamed again")
	// Move the relay's clock through the relay's own waits until the next event frame reaches the
	// resumed subscription (relayClock.stepOwn, never while a statement of its listener is in
	// flight): the relay publishes since (which the subscription must drop) and then the rename
	// above it. arrival passes over heartbeats, and sends every frame queued before the socket's end
	// ahead of that end.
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
	// An issue with no spec, whose document settles nothing, so nothing commits but the test's own
	// writes and the relay's cursor stands where the subscription was handed it.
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

// TestTheEventFeedResumesAfterTheEventLogIsResetBeneathTheReader: the browser suite empties the event
// log between its scenarios (e2e/reset.ts deletes its rows and restarts its ids; this test truncates
// it with `restart identity`, which does the same), so the next row's id is 1 again. The relay
// notices, ends every open subscription (ended, behind), and the page
// subscribes again -- and a page only ever raises its cursor, never lowers it, so it comes back
// naming a since above the new log's head. Without the clamp, catch-up (`id > since`) matches
// nothing and the live loop drops every event of the new log for ever, because they all sit at or
// below that stale since: a reader silent for good, on a socket that stays open and heartbeats, with
// nothing logged and nothing failed.
//
// The assertion is the frame of an event committed after the reset, whose id is below the pre-reset
// head this subscription resumed from. It can reach the page only through a since the subscription
// clamped to the head it resolved; an unclamped since drops it, and the only frame this page then
// ever sees is a heartbeat.
func TestTheEventFeedResumesAfterTheEventLogIsResetBeneathTheReader(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Issue", "A spec")
	renameIssue(t, rig.handler, issue.Key, "Renamed before the reset")
	head := eventHead(t, rig.database)
	if _, err := rig.database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}

	// What the page resubscribes with after the relay ended its subscription: the last id it saw,
	// which the reset has left above the whole new log.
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

// gatedStream is a liveStreamer whose SendWait waits for its gate to open, as a socket's does for
// room while its page reads nothing, and then hands each frame to frames.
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
	select {
	case stream.frames <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (stream *gatedStream) Holds(string) bool { return false }

// next is the next frame the subscription sent. Its one bound is the test binary's deadline less
// testwait's margin.
func (stream *gatedStream) next(t *testing.T, what string) any {
	t.Helper()
	return testwait.Receive(t, what, stream.frames)
}

// feedNext is the next frame an events subscription on database's server sent: a frame of the
// event feed, which stands behind that server's event horizon, so the wait is the horizon's.
func (stream *gatedStream) feedNext(t *testing.T, database *store.Store, what string) any {
	t.Helper()
	return horizontest.WaitInProcess(t, what, stream.frames, database)
}

// stopOnCleanup registers the stop of running on t's cleanup: the subscription's cancel, then the
// shared wait for its goroutine to return, whose text names the subscription by kind.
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

	// More events in one commit than the relay holds for one subscriber, and fewer than the
	// replay's bound, so the catch-up covers the whole of what the drop lost.
	head := seedEvents(t, database, issue, liveEventsBuffer+10, 0)
	if head > maxLiveReplay {
		t.Fatalf("the backlog of %d events is past the replay's bound of %d", head, maxLiveReplay)
	}
	horizontest.PollInProcess(t, "the relay drops the subscription that fell behind", database, func() bool {
		return relaySubscribers(relay) == 0
	})

	// Once there is room again the subscription sends what it held and what it caught up on.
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

	// And it goes on live on the subscription it made instead of the dropped one.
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

	// More events in one commit than the relay holds for one subscriber, and past the replay's
	// bound, so nothing can catch the subscription up.
	seeded := seedEvents(t, database, issue, liveEventsBuffer+maxLiveReplay+2, 0)
	horizontest.PollInProcess(t, "the relay drops the subscription that fell behind", database, func() bool {
		return relaySubscribers(relay) == 0
	})
	// The relay publishes the backlog a page at a time, and the replay's bound is larger than a
	// page: a subscription let go after the first page would catch up page by page, each within
	// the bound, and never be owed its end. So the relay first publishes the whole backlog, and
	// the catch-up after the drop then faces all of it at once.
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

	// The page's resubscribe, from the last id it applied, resolves its position - the backlog it
	// missed is past the replay's bound, so it starts at the head and refreshes what it shows
	// (replay_complete false) - and is served what commits next.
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
	// The subscription logs its warning before it arms the retry (endEventsAfterFailure), so with
	// the retry armed the record is already kept, and this read waits for nothing.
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
	// Nothing of what it already sent follows: the relay publishes into the subscription in id
	// order, so a resend of an event the catch-up sent would reach the page ahead of the next
	// commit's.
	renameIssue(t, handler, issue, "Renamed after the catch-up")
	frame, ok := stream.feedNext(t, database, "the commit after the catch-up").(LiveEventFrame)
	if !ok {
		t.Fatalf("frame = %+v, want the event of the commit after the catch-up", frame)
	}
	if id := mustEventFrameID(t, frame); id <= head {
		t.Fatalf("the subscription sent event %d after the catch-up reached the head %d", id, head)
	}
}

// catchUpOfTheTest marks the context of the subscription a test holds the catch-up read of
// (catchUpHold).
type catchUpOfTheTest struct{}

// catchUpHold is a tracer on the server's pool (testServerOptions.tracer) that holds the first read
// of events after an id (readEventsAfterID, eventSelect) sent under a context catchUpOfTheTest
// marks, on that read's own goroutine before pgx sends it: an events subscription's catch-up read,
// which comes after its relay subscription and its read of the log's head. held closes once it is
// held; release lets it go, and a cleanup of the test lets it go too.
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
	// Nothing more of the stopped subscription reaches the page: a frame it had queued is on the
	// socket's stream ahead of the events_start of a subscription the page makes now, which the
	// page would then read second. A stopped feed that went on would join the relay again when its
	// channel closed, which the count of the relay's subscriptions shows.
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
	// Every refusal runs synchronously on the socket's read loop before its error frame is sent,
	// and the valid subscriptions below act as a later marker on the same socket: any frame a
	// refused view sent would arrive ahead of h's events_start, which eventsStart then fails on,
	// and any subscription it started would show in relay.starting or in the relay's subscriber
	// count.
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
	// The view and the resume each kind takes, which the refusals above differ from: these start.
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

// TestTheDisconnectHookSendsTheEventFeedThroughItsResume: the live disconnect hook closes every
// socket with 1012, as a restart does, which drives a page through its reconnect without seeding
// thousands of events: the page reopens its socket and resubscribes from the last id it applied, and
// is sent what committed since.
func TestTheDisconnectHookSendsTheEventFeedThroughItsResume(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")

	client := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, client, "events", new(int64(0)))
	if _, project := nextEvent(t, client, "events"); project.Type != "project.created" {
		t.Fatalf("first replayed event = %+v, want project.created", project)
	}
	if _, replayed := nextEvent(t, client, "events"); replayed.Type != "issue.created" {
		t.Fatalf("second replayed event = %+v, want issue.created", replayed)
	}

	if disconnect := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/live/_test/disconnect", nil, "agent-token"); disconnect.Code != http.StatusOK {
		t.Fatalf("disconnect hook: status=%d body=%s", disconnect.Code, disconnect.Body.String())
	}
	if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
		t.Fatalf("the disconnect hook closed the socket with %d, want 1012", code)
	}
	// The close frame reaches the page before the handler's deferred teardown has ended its
	// subscriptions; the socket leaves the server's set only after that teardown, so wait for it.
	rig.sockets(t, 0)
	if subscribers := relaySubscribers(rig.served.eventRelay); subscribers != 0 {
		t.Fatalf("the relay holds %d subscriptions once the socket closed", subscribers)
	}

	// A page reopening after this close resumes from the last id it applied, not from 0.
	renameIssue(t, rig.handler, issue, "Renamed after disconnect")
	resumed := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, resumed, "events", new(int64(2))); start != 2 {
		t.Fatalf("the resumed subscription starts after %d, want 2", start)
	}
	if _, event := nextEvent(t, resumed, "events"); event.ID != 3 || event.Type != "issue.updated" {
		t.Fatalf("resumed replay after the disconnect = %+v, want event 3, the issue.updated", event)
	}
}

// GET /api/v1/events and its test hook are gone, test hooks or not: the event feed is the live
// socket's.
func TestTheEventsRouteIsGone(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
	for _, request := range []struct{ method, target string }{
		{http.MethodGet, "/api/v1/events"},
		{http.MethodGet, "/api/v1/events?since=0"},
		{http.MethodPost, "/api/v1/events/_test/disconnect"},
	} {
		if response := dispatchRequest(t, rig.handler, request.method, request.target, nil, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("%s %s: status=%d, want 404", request.method, request.target, response.Code)
		}
	}
}

// liveFixtureEventBody is the markdown liveFixtureEvent's comment stores, and the text its
// frame's one tree is read from.
const liveFixtureEventBody = "**Ship it** on Friday."

// liveFixtureEvent is the event fixtures/live/event.json's frame carries: a comment written on an
// issue, as the event log reads it back. Its payload stores markdown, so the frame carries the
// tree of that body as every live event frame carries the trees of the texts it holds.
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

// liveFixtureBlockID is the block id the fixture event's body reads with: the display read mints
// one for the paragraph it makes, and a fixture a test compares byte for byte cannot hold a new
// one each run (pmdoc.SetBlockIDGenerator, which exists for exactly this).
const liveFixtureBlockID = "1f1d4c7a-0b4e-4f1f-9f2b-6d0f0c0a0b01"

// liveFixtureEventFrame is the frame fixtures/live/event.json holds, built with that one id. The
// tree is read once per process and kept by its text (pmdoc.DisplayJSON), so every test that
// builds this frame has to build it this way or the kept tree would carry a minted id.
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
// the socket's writer keeps those bytes; and fixtures/live/event.json, which the contracts' and
// the dashboard's tests read, is that frame.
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

	fixture, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "live", "event.json"))
	if err != nil {
		t.Fatalf("read the event frame fixture (TestTheLiveFixturesAreWhatTheDiffWrites -update writes it): %v", err)
	}
	var held LiveEventFrame
	if err := json.Unmarshal(fixture, &held); err != nil {
		t.Fatalf("decode the event frame fixture: %v", err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, held.Event); err != nil {
		t.Fatalf("compact the fixture's event: %v", err)
	}
	if held.Type != frame.Type || held.Sub != frame.Sub || held.ID != frame.ID || !bytes.Equal(compact.Bytes(), encoded) {
		t.Fatalf("fixtures/live/event.json holds %s, want the frame %s", fixture, written)
	}
}
