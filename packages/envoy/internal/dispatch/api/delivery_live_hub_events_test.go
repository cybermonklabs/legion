package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const hubActsWithin = time.Second

// TestAHubActsOnACommittedEventWhileALowerWriteIsOpen: a write of one issue draws an event id and
// stays open, which holds the safe horizon below every later id. An event of another issue reaches
// its view within a second all the same, in the hub that ran when the write began and in one that
// starts while it is open. Once the write commits, its event reaches the view too, though its id
// lies below the ones that the hub has taken. Until then each hub's position stays below that id.
func TestAHubActsOnACommittedEventWhileALowerWriteIsOpen(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedHubSettings(t, database)
	held := createHubIssue(t, handler, map[string]any{"title": "Held"})
	other := createHubIssue(t, handler, map[string]any{"title": "Other"})
	upsertPR(t, database, prNaming(1, noonToday().Add(-3*time.Hour), held))
	upsertPR(t, database, prNaming(2, noonToday().Add(-2*time.Hour), other))
	meter := testwait.StartStallMeter(t)

	watch := func() (*hubRig, *fakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := hubOn(t, handler, database, deps, newNoonHubClock(), nil)
		conn := newFakeLiveConn()
		rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
		body := conn.snapshot(t, "t").Body
		rig.settle(t)
		return rig, conn, body
	}
	titleWithin := func(conn *fakeLiveConn, body json.RawMessage, committed time.Time, key, title, what string) json.RawMessage {
		t.Helper()
		return requireTitleWithin(t, handler, database, meter, conn, body, committed, key, title, what)
	}

	first, conn, body := watch()
	ctx := t.Context()
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write that stays open: %v", err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(context.Background()) })
	low, err := deps.Events.Append(ctx, open, issueOwner(held).event("issue.updated", model.Actor{Kind: "user", ID: "alice"},
		map[string]any{"key": held, "title": "Held no more", "status": "todo"}))
	if err != nil {
		t.Fatalf("append the event of the write that stays open: %v", err)
	}
	if _, err := open.Exec(ctx, `update issues set title = 'Held no more' where key = $1`, held); err != nil {
		t.Fatalf("retitle the issue in the write that stays open: %v", err)
	}

	patchHubIssue(t, handler, other, map[string]any{"title": "Other, once"})
	committed := time.Now()
	if high := eventHead(t, database); high <= low.ID {
		t.Fatalf("the event of the open write has the id %d and the committed one %d, want the open one below", low.ID, high)
	}
	standsBelowTheOpenWrite := func(rig *hubRig, taken int64) {
		t.Helper()
		rig.waitFor(t, 0, fmt.Sprintf("the end of the look that took event %d", taken), func(note deliveryHubNote) bool {
			return note.what == "events read" && note.eventID >= taken
		})
		if n := rig.count(0, func(note deliveryHubNote) bool { return note.what == "events read" && note.through >= low.ID }); n != 0 {
			t.Errorf("%d looks left the hub's position at or above %d, the id of a write that is still open", n, low.ID)
		}
	}
	titleWithin(conn, body, committed, other, "Other, once", "an event above an open write")
	standsBelowTheOpenWrite(first, eventHead(t, database))
	first.stop()

	restarted, conn, body := watch()
	patchHubIssue(t, handler, other, map[string]any{"title": "Other, twice"})
	body = titleWithin(conn, body, time.Now(), other, "Other, twice", "an event above an open write, in a hub that started while it was open")
	restarted.settle(t)
	standsBelowTheOpenWrite(restarted, eventHead(t, database))

	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the write that stayed open: %v", err)
	}
	titleWithin(conn, body, time.Now(), held, "Held no more", "the event of the write that was open")
	restarted.requireNothingSent(t, conn, "the three retitles")
}

func requireTitleWithin(t *testing.T, handler http.Handler, database *store.Store, meter *testwait.StallMeter, conn *fakeLiveConn, body json.RawMessage, committed time.Time, key, title, what string) json.RawMessage {
	t.Helper()
	delta := conn.delta(t, "t")
	testwait.OnTimeWithin(t, meter, what+" on the view", committed, hubActsWithin, 0)
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != title {
		t.Fatalf("after %s the delta's issue_titles = %v, want %s titled %q", what, got, key, title)
	}
	return requireLandsOnRead(t, handler, database, deliveryLiveTimeline, body, delta, "")
}

// TestAHubActsWhileAWriteHoldsTheChangeLog: a pull request's write holds the change log's lock and
// stands at its commit. An event of another issue reaches its view, and new Legion facts recompute
// the Legion board, within a second all the same, in the hub that ran when the write took the lock
// and in one that starts while it holds it. The write's own change reaches the view once it commits.
func TestAHubActsWhileAWriteHoldsTheChangeLog(t *testing.T) {
	t.Parallel()
	const project = "BOARD"
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedHubSettings(t, database)
	credited := createHubIssue(t, handler, map[string]any{"title": "Credited"})
	other := createHubIssue(t, handler, map[string]any{"title": "Other"})
	seedLegionProjects(t, handler, project)
	nameLegionDaemon(t, handler, project, "http://legion-hub.internal:13370")
	now := noonToday()
	seedLegionBoard(t, database, project, now)
	pr := hubPR(1, now.Add(-3*time.Hour))
	upsertPR(t, database, pr)
	upsertPR(t, database, prNaming(2, now.Add(-2*time.Hour), other))
	board := legionView(project)
	meter := testwait.StartStallMeter(t)

	watch := func() (*hubRig, *fakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := hubOn(t, handler, database, deps, newNoonHubClock(), nil)
		conn, onBoard := newFakeLiveConn(), newFakeLiveConn()
		rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
		rig.hub.Subscribe(onBoard, subscribeFrame("b", board))
		body := conn.snapshot(t, "t").Body
		onBoard.snapshot(t, "b")
		rig.settle(t)
		return rig, conn, body
	}
	actsOnBoth := func(rig *hubRig, conn *fakeLiveConn, body json.RawMessage, title string, worked time.Time, hub string) json.RawMessage {
		t.Helper()
		patchHubIssue(t, handler, other, map[string]any{"title": title})
		body = requireTitleWithin(t, handler, database, meter, conn, body, time.Now(), other, title, "an event while a write holds the change log, in "+hub)
		mark := rig.mark()
		writeIssueFacts(t, database, project, project+"-4", project+"-3", worked, worked.Add(time.Hour), nil)
		committed := time.Now()
		rig.waitFor(t, mark, "a recompute of the Legion board for the facts that wait, in "+hub, recomputeOfView(t, board))
		testwait.OnTimeWithin(t, meter, "new facts on the Legion board in "+hub, committed, hubActsWithin, 0)
		return body
	}

	first, conn, body := watch()
	write := deliverytest.HoldPullRequestWrite(t, database, pr, credited)
	actsOnBoth(first, conn, body, "Other, once", now.Add(-5*time.Hour), "the hub that ran before")
	first.stop()
	restarted, conn, body := watch()
	body = actsOnBoth(restarted, conn, body, "Other, twice", now.Add(-4*time.Hour), "a hub that started meanwhile")

	write.Commit(t)
	committed := time.Now()
	delta := conn.delta(t, "t")
	testwait.OnTimeWithin(t, meter, "the change of the write that held the log", committed, hubActsWithin, 0)
	if got := liveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Errorf("after the write that held the log commits the delta upserts %v, want its pull request", got)
	}
	requireLandsOnRead(t, handler, database, deliveryLiveTimeline, body, delta, "")
	deliverytest.AwaitNoWaitingChange(t, database)
}

// TestAWaitingChangeMarksABoardThatIsBeingRead: a change that waits for the change log's lock has no
// place in the log to compare with a read's. One that commits after the board was read, and before
// that read has ended, makes the board be read once more, and looking at it again makes no further
// read.
func TestAWaitingChangeMarksABoardThatIsBeingRead(t *testing.T) {
	t.Parallel()
	const project = "HUB"
	var pause *notePause
	rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
	seedLegionProjects(t, rig.handler, project)
	nameLegionDaemon(t, rig.handler, project, "http://legion-hub.internal:13370")
	seedLegionBoard(t, rig.database, project, rig.clock.Now())
	board := legionView(project)
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("b", board))
	conn.snapshot(t, "b")
	rig.settlePastQuiet(t)
	deliverytest.HoldChangeLog(t, rig.database)
	worked := rig.clock.Now().Add(-5 * time.Hour)
	start := rig.mark()
	requireReads := func(want int, when string) {
		t.Helper()
		if n := rig.count(start, recomputeOfView(t, board)); n != want {
			t.Errorf("%s the board was read %d times, want %d", when, n, want)
		}
	}

	point := pause.at(noteIs("recompute read"))
	writeIssueFacts(t, rig.database, project, "HUB-4", "HUB-3", worked, worked.Add(time.Hour), nil)
	rig.passQuiet(t)
	point.wait(t, "of the board's read, before it ends")
	writeIssueFacts(t, rig.database, project, "HUB-8", "HUB-3", worked, worked.Add(time.Hour), nil)
	rig.hub.catchUpNow()
	point.proceed()
	rig.settlePastQuiet(t)
	requireReads(2, "after a change that waits committed during the board's read")
	rig.settlePastQuiet(t)
	requireReads(2, "after another look at the changes that wait")
}

// TestAHubBehindTheLogGoesOnFromItsPosition: more events than one read takes commit while the hub's
// intake is held. The hub then takes each of them once, in the order of their ids, and recomputes
// only the view whose issue one of them changed. It does not start again in the log.
func TestAHubBehindTheLogGoesOnFromItsPosition(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
	seedHubSettings(t, rig.database)
	key := createHubIssue(t, rig.handler, map[string]any{"title": "Ship widgets"})
	upsertPR(t, rig.database, prNaming(1, rig.clock.Now().Add(-3*time.Hour), key))
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	rig.hub.Subscribe(conn, subscribeFrame("p", livePipelineView(nil)))
	held := conn.firstSnapshots(t, "t", "p")["t"].Body
	rig.settlePastQuiet(t)

	start := rig.mark()
	point := pause.at(noteIs("event"))
	testcleanup.Add(t, point.proceed)
	unread := projectOwner("HUB").event("user_state.updated", model.Actor{Kind: "user", ID: "alice"}, map[string]any{})
	first := appendHubEvent(t, rig, unread)
	point.wait(t, "event")
	patchHubIssue(t, rig.handler, key, map[string]any{"title": "Ship the widgets"})
	last := appendHubEvents(t, rig, 1200, unread)
	var committed int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where id >= $1`, first.ID).Scan(&committed); err != nil {
		t.Fatalf("count the events that the hub is behind: %v", err)
	}
	point.proceed()
	rig.waitForEventCursor(t, last.ID, "the events that committed while the intake was held")
	rig.passQuiet(t)

	delta := conn.delta(t, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != "Ship the widgets" {
		t.Fatalf("the delta's issue_titles = %v, want %s retitled", got, key)
	}
	requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, held, delta, "")
	rig.requireNothingSentPastQuiet(t, conn, "the retitled issue's delta")
	applied := rig.eventsApplied(start)
	if len(applied) != committed || !slices.IsSorted(applied) || len(slices.Compact(slices.Clone(applied))) != committed {
		t.Fatalf("the hub applied %d events, want each of the %d from %d to %d once and in order", len(applied), committed, first.ID, last.ID)
	}
	if n := rig.recomputesSince(start); n != 1 {
		t.Fatalf("the hub recomputed %d views, want the one that names the retitled issue", n)
	}
	if n := rig.count(start, noteIs("events seeded")); n != 0 {
		t.Fatalf("the hub started again in the log %d times, want none", n)
	}
}

// TestAHubReadsOnPastTheLargestFourByteEventID: Postgres gives a parameter compared with a bare
// number the type integer, which holds no id above 2,147,483,647.
func TestAHubReadsOnPastTheLargestFourByteEventID(t *testing.T) {
	t.Parallel()
	rig := newStillHubRig(t, nil)
	seedHubSettings(t, rig.database)
	createHubIssue(t, rig.handler, map[string]any{"title": "Hold the project"})
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	conn.snapshot(t, "t")
	rig.settle(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `select setval('events_id_seq', $1)`, int64(math.MaxInt32)); err != nil {
		t.Fatalf("move the event ids on: %v", err)
	}
	event := projectOwner("HUB").event("user_state.updated", model.Actor{Kind: "user", ID: "alice"}, map[string]any{})
	for _, which := range []string{"first", "second"} {
		appended := appendHubEvent(t, rig, event)
		if appended.ID <= math.MaxInt32 {
			t.Fatalf("the %s event has the id %d, want one above %d", which, appended.ID, math.MaxInt32)
		}
		rig.waitForEventCursor(t, appended.ID, "the "+which+" event above the largest four-byte id")
	}
}

// TestAHubPageAboveManyTakenEventsIsReadInTime reads above 40,000 events that the hub took while a
// write below them stayed open. It reads under the generic plan that Postgres settles on for a
// prepared statement, which a first call does not show.
func TestAHubPageAboveManyTakenEventsIsReadInTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seed := func(count int) []model.Event {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `
			insert into events (seq, type, actor, payload, notify)
			select 0, 'test.seeded', '{"kind":"system","id":"test"}', '{}', false from generate_series(1, $1::int)
			returning id, created_at`, count)
		if err != nil {
			t.Fatalf("seed %d events: %v", count, err)
		}
		seeded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (event model.Event, err error) {
			return event, row.Scan(&event.ID, &event.CreatedAt)
		})
		if err != nil {
			t.Fatalf("seed %d events: %v", count, err)
		}
		return seeded
	}
	var log hubEventLog
	for _, event := range seed(40_000) {
		log.taken.Take(event.ID, event.CreatedAt)
	}
	log.position = log.taken.IDs()[0] - 1
	untaken := seed(3)
	limited := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
		config.ConnConfig.RuntimeParams["statement_timeout"] = "2s"
	})
	hub := newDeliveryHub(directServer(Deps{Store: limited}), t.Context(), nil)
	page, err := hub.eventPage(t.Context(), &log)
	if err != nil {
		t.Fatalf("read the page above %d taken events: %v", len(log.taken.IDs()), err)
	}
	same := func(read, want model.Event) bool { return read.ID == want.ID }
	if !slices.EqualFunc(page, untaken, same) {
		t.Errorf("the page above the taken events holds %d events, want the %d untaken", len(page), len(untaken))
	}
}

// TestAReadThatGoesOnFailingHasOneRetryWaiting: the hub looks again on every wake, so reads that go
// on failing must not each leave a retry behind.
func TestAReadThatGoesOnFailingHasOneRetryWaiting(t *testing.T) {
	t.Parallel()
	inbox := &hubInbox{filled: make(chan struct{}, 1)}
	events := func(heard *hubHeard) { heard.events = true }
	if !inbox.retry("events", events) || inbox.retry("events", events) {
		t.Fatal("two failed reads of the events must leave one retry waiting")
	}
	if !inbox.retry("changes", func(heard *hubHeard) { heard.changes = true }) {
		t.Fatal("a failed read of the changes has no retry, because one of the events waits")
	}
	var heard hubHeard
	testwait.Until(t, "both retries", func() (hubHeard, bool) {
		again := inbox.take()
		heard.events, heard.changes = heard.events || again.events, heard.changes || again.changes
		return heard, heard.events && heard.changes
	})
	if !inbox.retry("events", events) {
		t.Fatal("a read that fails after its retry ran must have another")
	}
}

// TestASlowViewDelaysNoOther holds one view's read open for five seconds. Meanwhile the issue of
// each of four other views changes once, and each view shows its change within a second of the
// commit. Each view covers a day of its own, whose one pull request a deploy of that day ships, so
// it names one issue that no other view names.
func TestASlowViewDelaysNoOther(t *testing.T) {
	t.Parallel()
	const heldFor = 5 * time.Second
	var slow string
	var armed, released atomic.Bool
	reading := make(chan struct{})
	rig := newHubRig(t, func(hub *deliveryHub) {
		observe := hub.observe
		hub.observe = func(note deliveryHubNote) {
			observe(note)
			if note.what == "recompute position" && note.view == slow && armed.CompareAndSwap(true, false) {
				close(reading)
				select {
				case <-time.After(heldFor):
				case <-hub.lifetime.Done():
				}
				released.Store(true)
			}
		}
	})
	seedHubSettings(t, rig.database)
	type page struct {
		issue string
		conn  *fakeLiveConn
		body  json.RawMessage
	}
	pages := make([]page, 5)
	views := make([]DeliveryLiveView, len(pages))
	for n := range pages {
		day := rig.clock.Now().Add(-time.Duration(n+2) * 24 * time.Hour)
		pages[n] = page{issue: createHubIssue(t, rig.handler, map[string]any{"title": "Issue " + strconv.Itoa(n)}), conn: newFakeLiveConn()}
		upsertPR(t, rig.database, prNaming(n+1, day.Add(time.Hour), pages[n].issue))
		if _, err := rig.database.Pool.Exec(t.Context(), `
			with shipping as (
				insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
				values ('acme/widgets', 'delivery', $2, $3, 'route', '{"kind":"user","id":"alice"}') returning id
			)
			insert into pull_request_deploys (repo, number, merge_sha, deploy_id) select 'acme/widgets', $1, $2, id from shipping`,
			n+1, fmt.Sprintf("%040x", n+1), day.Add(3*time.Hour)); err != nil {
			t.Fatalf("ship the pull request of day %d on that day: %v", n, err)
		}
		views[n] = timelineRange(day, day.Add(4*time.Hour), "")
	}
	spec, refusal := parseDeliveryLiveView(views[0])
	if refusal != nil {
		t.Fatalf("read the slow view: %+v", refusal)
	}
	slow = spec.key
	for n := range pages {
		rig.hub.Subscribe(pages[n].conn, subscribeFrame("t", views[n]))
		pages[n].body = pages[n].conn.snapshot(t, "t").Body
		if n > 0 {
			pages[n].conn.freshness(t, "the verdict after the snapshot")
		}
		var named struct {
			Titles map[string]string `json:"issue_titles"`
		}
		if err := json.Unmarshal(pages[n].body, &named); err != nil || len(named.Titles) != 1 || named.Titles[pages[n].issue] == "" {
			t.Fatalf("view %d names the issues %v (%v), want %s alone", n, named.Titles, err, pages[n].issue)
		}
	}
	rig.settle(t)
	meter := testwait.StartStallMeter(t)

	armed.Store(true)
	patchHubIssue(t, rig.handler, pages[0].issue, map[string]any{"title": "Slow"})
	testwait.Receive(t, "the slow view's read", reading)
	committed := make([]time.Time, len(pages))
	for n := 1; n < len(pages); n++ {
		patchHubIssue(t, rig.handler, pages[n].issue, map[string]any{"title": "Changed"})
		committed[n] = time.Now()
	}
	deltas := make([]DeliveryLiveDelta, len(pages))
	for n := 1; n < len(pages); n++ {
		deltas[n] = pages[n].conn.delta(t, "t")
		testwait.OnTimeWithin(t, meter, "the change of view "+strconv.Itoa(n)+" beside a view whose read is held", committed[n], hubActsWithin, 0)
	}
	if released.Load() {
		t.Fatal("the slow view's read ended before the other views had shown their changes")
	}
	for n := 1; n < len(pages); n++ {
		if got := liveMapValues(t, deltas[n], "issue_titles"); got[pages[n].issue] != "Changed" {
			t.Fatalf("view %d's delta has issue_titles %v, want %s retitled", n, got, pages[n].issue)
		}
		requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, pages[n].body, deltas[n], "")
	}
	delta := pages[0].conn.delta(t, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[pages[0].issue] != "Slow" {
		t.Fatalf("the slow view's delta has issue_titles %v, want %s retitled", got, pages[0].issue)
	}
}
