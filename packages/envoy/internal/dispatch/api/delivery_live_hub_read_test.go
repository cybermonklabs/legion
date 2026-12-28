package api

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type notePause struct {
	mu    sync.Mutex
	armed *pausePoint
}

type pausePoint struct {
	match   func(deliveryHubNote) bool
	each    bool
	reached chan struct{}
	reach   sync.Once
	note    deliveryHubNote
	resume  chan struct{}
	once    sync.Once
}

func pauseNotes(hub *deliveryHub) *notePause {
	pause := &notePause{}
	observe, lifetime := hub.observe, hub.lifetime
	hub.observe = func(note deliveryHubNote) {
		observe(note)
		pause.mu.Lock()
		point := pause.armed
		if point == nil || !point.match(note) {
			pause.mu.Unlock()
			return
		}
		if !point.each {
			pause.armed = nil
		}
		point.reach.Do(func() {
			point.note = note
			close(point.reached)
		})
		pause.mu.Unlock()
		select {
		case <-point.resume:
		case <-lifetime.Done():
		}
	}
	return pause
}

func (p *notePause) at(match func(deliveryHubNote) bool) *pausePoint {
	return p.arm(&pausePoint{match: match})
}

func (p *notePause) atEach(match func(deliveryHubNote) bool) *pausePoint {
	return p.arm(&pausePoint{match: match, each: true})
}

func (p *notePause) arm(point *pausePoint) *pausePoint {
	point.reached, point.resume = make(chan struct{}), make(chan struct{})
	p.mu.Lock()
	p.armed = point
	p.mu.Unlock()
	return point
}

func (p *pausePoint) wait(t *testing.T, what string) deliveryHubNote {
	t.Helper()
	testwait.Receive(t, "the hub's note "+what, p.reached)
	return p.note
}

func (p *pausePoint) proceed() { p.once.Do(func() { close(p.resume) }) }

func noteIs(what string) func(deliveryHubNote) bool {
	return func(note deliveryHubNote) bool { return note.what == what }
}

func (r *hubRig) recomputesSince(mark int) int {
	return r.count(mark, recomputeBegin(deliveryCauseChange))
}

func TestAMarkMadeBeforeAReadTakesItsPositionIsThatReadsToAnswer(t *testing.T) {
	t.Parallel()
	holds := []struct {
		name  string
		match func(deliveryHubNote) bool
	}{
		{"before its position", recomputeBegin(deliveryCauseChange)},
		{"past its position", noteIs("recompute position")},
	}
	for _, hold := range holds {
		t.Run(hold.name, func(t *testing.T) {
			var pause *notePause
			rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
			seedHubSettings(t, rig.database)
			conn := newFakeLiveConn()
			rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
			held := conn.snapshot(t, "t").Body
			rig.settlePastQuiet(t)

			start := rig.mark()
			point := pause.at(hold.match)
			upsertPR(t, rig.database, hubPR(1, rig.clock.Now().Add(-2*time.Hour)))
			rig.passQuiet(t)
			note := point.wait(t, hold.name)
			upsertPR(t, rig.database, hubPR(2, rig.clock.Now().Add(-time.Hour)))
			second := latestChange(t, rig.database)
			rig.hub.catchUpNow()
			if changeSeq, _ := rig.cursors(); changeSeq != second {
				t.Fatalf("the hub's change cursor while the read is held = %d, want the second merge's %d", changeSeq, second)
			}
			if note.what == "recompute position" && note.through >= second {
				t.Fatalf("the read's position %d already holds the second merge (%d): the window was not forced", note.through, second)
			}
			point.proceed()

			delta := conn.delta(t, "t")
			if got := slices.Sorted(slices.Values(liveUpsertIDs(t, delta, "prs"))); !slices.Equal(got, []string{"acme/widgets#1", "acme/widgets#2"}) {
				t.Fatalf("the recompute's delta upserts %v, want both merges", got)
			}
			requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, held, delta, "")
			rig.settlePastQuiet(t)
			holdsSecond := func(note deliveryHubNote) bool {
				return note.what == "recompute position" && note.through >= second
			}
			if n := rig.count(start, holdsSecond); note.what == "recompute begin" && n != 1 {
				t.Fatalf("reads whose position holds the second merge = %d, want the held read's 1", n)
			}
			if n := rig.recomputesSince(start); n != 1 {
				t.Fatalf("recomputes for two merges the one read holds = %d, want 1", n)
			}
		})
	}
}

func TestAChangeAfterAReadsPositionRecomputesTheViewAgain(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
	seedHubSettings(t, rig.database)
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	held := conn.snapshot(t, "t").Body
	rig.settlePastQuiet(t)

	start := rig.mark()
	point := pause.at(noteIs("recompute read"))
	upsertPR(t, rig.database, hubPR(1, rig.clock.Now().Add(-2*time.Hour)))
	rig.passQuiet(t)
	note := point.wait(t, "recompute read")
	upsertPR(t, rig.database, hubPR(2, rig.clock.Now().Add(-time.Hour)))
	second := latestChange(t, rig.database)
	if note.through >= second {
		t.Fatalf("the read's position %d holds the second merge (%d)", note.through, second)
	}
	rig.hub.catchUpNow()
	point.proceed()

	first := conn.delta(t, "t")
	if got := liveUpsertIDs(t, first, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Fatalf("the first recompute's delta upserts %v, want only the merge its read held", got)
	}
	held = applyLiveDelta(t, deliveryLiveTimeline, held, first)
	rig.passQuiet(t)
	again := conn.delta(t, "t")
	if got := liveUpsertIDs(t, again, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
		t.Fatalf("the second recompute's delta upserts %v, want the merge after the read", got)
	}
	requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, held, again, "")
	rig.settlePastQuiet(t)
	if n := rig.recomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a merge and one after its read = %d, want 2", n)
	}
}

// TestAnOlderReadPutsBackNoOldUnfetchableCount holds a view's read that counted no unfetchable pull
// request, and lets another view's later read, which counted one, end first.
func TestAnOlderReadPutsBackNoOldUnfetchableCount(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
	seedHubSettings(t, rig.database)
	upsertPR(t, rig.database, hubPR(1, rig.clock.Now().Add(-3*time.Hour)))
	conn := newFakeLiveConn()
	timeline, pipeline := presetView(deliveryLiveTimeline, 7, ""), livePipelineView(nil)
	rig.hub.Subscribe(conn, subscribeFrame("t", timeline))
	rig.hub.Subscribe(conn, subscribeFrame("p", pipeline))
	conn.firstSnapshots(t, "t", "p")
	rig.settlePastQuiet(t)
	ofView := func(view DeliveryLiveView, what string) func(deliveryHubNote) bool {
		t.Helper()
		spec, refusal := parseDeliveryLiveView(view)
		if refusal != nil {
			t.Fatalf("read the %s view: %+v", view.Kind, refusal)
		}
		return func(note deliveryHubNote) bool { return note.what == what && note.view == spec.key }
	}

	start := rig.mark()
	older := pause.at(ofView(timeline, "recompute read"))
	testcleanup.Add(t, older.proceed)
	upsertPR(t, rig.database, hubPR(2, rig.clock.Now().Add(-2*time.Hour)))
	rig.passQuiet(t)
	older.wait(t, "of the timeline's read, which has counted")
	rig.waitFor(t, start, "the end of the pipeline's read beside it", ofView(pipeline, "recompute end"))

	if err := delivery.MarkPullRequestUnfetchable(t.Context(), rig.database.Pool, "acme/widgets", 1, "the pull request is gone"); err != nil {
		t.Fatalf("mark the pull request unfetchable: %v", err)
	}
	rig.hub.catchUpNow()
	rig.waitChangeCursor(t, latestChange(t, rig.database))
	rig.clock.Advance(viewQuiet)
	rig.waitFreshnessHeard(t, "the later read to count the unfetchable pull request", func(heard deliveryFreshnessHeard) bool {
		return heard.unfetchable.count == 1
	})
	older.proceed()
	rig.settlePastQuiet(t)

	var counts []int
	for len(conn.frames) > 0 {
		if fresh, ok := (<-conn.frames).frame.(DeliveryLiveFreshness); ok {
			counts = append(counts, fresh.Freshness.UnfetchableCount)
		}
	}
	if !slices.Equal(counts, []int{1}) {
		t.Fatalf("the freshness frames carry the unfetchable counts %v, want 1 once: the held read's older count must not follow it", counts)
	}
}

func TestAChangeLogResetDuringAReadKeepsTheViewDirty(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
	seedHubSettings(t, rig.database)
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	held := conn.snapshot(t, "t").Body
	rig.settlePastQuiet(t)

	start := rig.mark()
	position := pause.at(noteIs("recompute position"))
	upsertPR(t, rig.database, hubPR(1, rig.clock.Now().Add(-2*time.Hour)))
	rig.passQuiet(t)
	note := position.wait(t, "recompute position")
	truncateChanges(t, rig.database)
	rig.hub.catchUpNow()
	if changeSeq, _ := rig.cursors(); changeSeq != 0 {
		t.Fatalf("the hub's change cursor after the reset = %d, want 0", changeSeq)
	}
	read := pause.at(noteIs("recompute read"))
	position.proceed()
	read.wait(t, "recompute read")
	upsertPR(t, rig.database, hubPR(2, rig.clock.Now().Add(-time.Hour)))
	rig.hub.catchUpNow()
	if changeSeq, _ := rig.cursors(); changeSeq != 1 || changeSeq > note.through {
		t.Fatalf("the hub's change cursor after the merge = %d, want 1, at or below the read's position %d", changeSeq, note.through)
	}
	read.proceed()

	first := conn.delta(t, "t")
	if got := liveUpsertIDs(t, first, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Fatalf("the first recompute's delta upserts %v, want only the merge its read held", got)
	}
	held = applyLiveDelta(t, deliveryLiveTimeline, held, first)
	rig.passQuiet(t)
	again := conn.delta(t, "t")
	if got := liveUpsertIDs(t, again, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
		t.Fatalf("the recompute after the reset's delta upserts %v, want the merge after the read", got)
	}
	requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, held, again, "")
	rig.settlePastQuiet(t)
	if n := rig.recomputesSince(start); n != 2 {
		t.Fatalf("recomputes across a reset during a read = %d, want 2", n)
	}
}

func TestAnIssueTitleChangeDuringTheReadThatFirstNamesItRecomputesAgain(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
	seedHubSettings(t, rig.database)
	issue := createHubIssue(t, rig.handler, map[string]any{"title": "Ship widgets"})
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	held := conn.snapshot(t, "t").Body
	rig.settlePastQuiet(t)

	start := rig.mark()
	point := pause.at(noteIs("recompute read"))
	upsertPR(t, rig.database, prNaming(1, rig.clock.Now().Add(-2*time.Hour), issue))
	rig.passQuiet(t)
	point.wait(t, "recompute read")
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": "Ship the widgets"})
	rig.waitForEventCursor(t, eventHead(t, rig.database), "the retitle while the read is held")
	point.proceed()

	first := conn.delta(t, "t")
	if got := liveMapValues(t, first, "issue_titles"); got[issue] != "Ship widgets" {
		t.Fatalf("the first recompute's issue_titles = %v, want %s under the title its read saw", got, issue)
	}
	held = applyLiveDelta(t, deliveryLiveTimeline, held, first)
	rig.passQuiet(t)
	again := conn.delta(t, "t")
	if got := liveMapValues(t, again, "issue_titles"); got[issue] != "Ship the widgets" {
		t.Fatalf("the second recompute's issue_titles = %v, want %s retitled", got, issue)
	}
	requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, held, again, "")
	rig.settlePastQuiet(t)
	if n := rig.recomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a merge and a retitle during its read = %d, want 2", n)
	}
}

func TestASessionTitleChangeDuringTheReadThatFirstNamesItRecomputesAgain(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
	seedHubSettings(t, rig.database)
	createHubIssue(t, rig.handler, map[string]any{"title": "Hold the project"})
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	held := conn.snapshot(t, "t").Body
	rig.settlePastQuiet(t)

	const session = "ses_hub_reader"
	start := rig.mark()
	point := pause.at(noteIs("recompute read"))
	pr := hubPR(1, rig.clock.Now().Add(-2*time.Hour))
	pr.Sessions = []string{session}
	upsertPR(t, rig.database, pr)
	rig.passQuiet(t)
	point.wait(t, "recompute read")
	appendHubEvent(t, rig, projectOwner("HUB").event("user_state.updated",
		model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: "Hub reader"}}, map[string]any{}))
	rig.waitForEventCursor(t, eventHead(t, rig.database), "the session's titled event while the read is held")
	point.proceed()

	first := conn.delta(t, "t")
	if got := liveMapValues(t, first, "session_titles"); got[session] != session {
		t.Fatalf("the first recompute's session_titles = %v, want %s shown by its id", got, session)
	}
	held = applyLiveDelta(t, deliveryLiveTimeline, held, first)
	rig.passQuiet(t)
	again := conn.delta(t, "t")
	if got := liveMapValues(t, again, "session_titles"); got[session] != "Hub reader" {
		t.Fatalf("the second recompute's session_titles = %v, want %s titled", got, session)
	}
	requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, held, again, "")
	rig.settlePastQuiet(t)
	if n := rig.recomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a merge and a session title during its read = %d, want 2", n)
	}
}
