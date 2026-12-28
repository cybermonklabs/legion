package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const hubActsWithin = time.Second

// TestAHubActsOnACommittedEventWhileALowerWriteIsOpen: a write of one issue draws an event id and
// stays open, which holds the safe horizon below every later id. An event of another issue reaches
// its view within a second all the same, in the hub that ran when the write began and in one that
// starts while it is open. Once the write commits, its event reaches the view too, though its id
// lies below the ones that the hub has taken.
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
		delta := conn.delta(t, "t")
		testwait.OnTimeWithin(t, meter, what+" on the view", committed, hubActsWithin, 0)
		if got := liveMapValues(t, delta, "issue_titles"); got[key] != title {
			t.Fatalf("after %s the delta's issue_titles = %v, want %s titled %q", what, got, key, title)
		}
		return requireLandsOnRead(t, handler, database, deliveryLiveTimeline, body, delta, "")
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
	titleWithin(conn, body, committed, other, "Other, once", "an event above an open write")
	first.stop()

	restarted, conn, body := watch()
	patchHubIssue(t, handler, other, map[string]any{"title": "Other, twice"})
	body = titleWithin(conn, body, time.Now(), other, "Other, twice", "an event above an open write, in a hub that started while it was open")
	restarted.settle(t)

	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the write that stayed open: %v", err)
	}
	titleWithin(conn, body, time.Now(), held, "Held no more", "the event of the write that was open")
	restarted.requireNothingSent(t, conn, "the three retitles")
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
