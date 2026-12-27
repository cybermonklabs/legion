package api

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLiveEventReplayByteBoundMeasuresOnlyReadersVisibleEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		hiddenPad       int
		ownerReplayDone bool
	}{
		{name: "small_hidden_log", hiddenPad: 0, ownerReplayDone: true},
		{name: "large_hidden_log", hiddenPad: 1 << 20, ownerReplayDone: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedPeople(t, database, "alice", "bob")
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			public := createPlainIssue(t, rig.handler, "OPEN")
			hidden := createPlainIssue(t, rig.handler, "VAULT")
			hideSocketProject(t, rig)

			since := eventHead(t, database)
			firstPublic := seedEvents(t, database, public, 1, 0)
			seedEvents(t, database, hidden, 17, tc.hiddenPad)
			secondPublic := seedEvents(t, database, public, 1, 0)

			outsider := rig.dialBuild(t, "dev", asUser("bob"))
			outStart := subscribeEventsStart(t, outsider, "events", &since)
			if outStart != liveEventsStart("events", since, true) {
				t.Fatalf("outsider events_start = %+v, want complete replay from %d", outStart, since)
			}
			for _, want := range []int64{firstPublic, secondPublic} {
				_, event := nextEvent(t, outsider, "events")
				if event.ID != want || event.IssueKey == nil || *event.IssueKey != public {
					t.Fatalf("outsider replayed event = %+v, want %d of %s", event, want, public)
				}
			}

			owner := rig.dialBuild(t, "dev", asUser("alice"))
			ownerStart := subscribeEventsStart(t, owner, "events", &since)
			if tc.ownerReplayDone {
				if ownerStart != liveEventsStart("events", since, true) {
					t.Fatalf("owner small-log events_start = %+v, want complete replay from %d", ownerStart, since)
				}
				sawHidden := false
				for {
					_, event := nextEvent(t, owner, "events")
					if event.IssueKey != nil && *event.IssueKey == hidden {
						sawHidden = true
					}
					if event.ID == secondPublic {
						break
					}
				}
				if !sawHidden {
					t.Fatal("authorized owner received no hidden-project event in small-log replay")
				}
			} else {
				if ownerStart != liveEventsStart("events", secondPublic, false) {
					t.Fatalf("owner large-log events_start = %+v, want incomplete from %d", ownerStart, secondPublic)
				}
			}
		})
	}
}

func TestLiveDeliveryFreshnessCountsOnlyVisibleUnfetchablePRsAndRedactsMeta(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	hideSocketProject(t, rig)
	seedHubSettings(t, database)

	publicPR := hubPR(1, clock.Now().Add(-3*time.Hour))
	publicPR.IssueKey = &public
	publicPR.Partial = true
	upsertPR(t, database, publicPR)

	hiddenPR := hubPR(2, clock.Now().Add(-2*time.Hour))
	hiddenPR.IssueKey = &hidden
	hiddenPR.Partial = true
	upsertPR(t, database, hiddenPR)

	if err := delivery.RecordEventAt(t.Context(), database.Pool); err != nil {
		t.Fatalf("record delivery event timestamp: %v", err)
	}
	recorded, err := delivery.GetSettings(t.Context(), database.Pool)
	if err != nil || recorded.LastEventAt == nil {
		t.Fatalf("read the delivery event timestamp: %+v, %v", recorded, err)
	}
	fixed := scopedDeliveryFreshnessError
	eventAt := map[string]*time.Time{"alice": recorded.LastEventAt, "bob": nil}

	view := timelineRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")
	alice := rig.dialBuild(t, "dev", asUser("alice"))
	bob := rig.dialBuild(t, "dev", asUser("bob"))

	alice.send(t, deliverySubscribe("timeline", view))
	aliceSnap := alice.snapshot(t, "timeline")
	requireLiveFreshnessBody(t, aliceSnap.Body, nil, true, eventAt["alice"], "alice initial no-error snapshot")
	hub.settleConnected(t)

	bob.send(t, deliverySubscribe("timeline", view))
	bobSnapInit := bob.snapshot(t, "timeline")
	requireLiveFreshnessBody(t, bobSnapInit.Body, nil, true, nil, "bob initial no-error snapshot")
	bobInit := bob.next(t, "bob initial freshness verdict")
	freshInit, ok := bobInit.(DeliveryLiveFreshness)
	if !ok {
		t.Fatalf("bob initial verdict = %+v, want DeliveryLiveFreshness", bobInit)
	}
	if freshInit.Freshness.LastEventAt != nil || freshInit.Freshness.LastError != nil || freshInit.Freshness.UnfetchableCount != 0 {
		t.Fatalf("bob initial freshness = %+v, want nil last_event_at, nil last_error, unfetchable_count=0", freshInit.Freshness)
	}
	hub.settlePastQuiet(t)

	raw := "GitHub 502 while reading " + hidden
	if err := delivery.RecordReconcileError(t.Context(), database.Pool, raw); err != nil {
		t.Fatalf("record reconcile error naming hidden issue: %v", err)
	}
	wantError := map[string]*string{"alice": &raw, "bob": &fixed}
	for name, client := range map[string]*socketClient{"alice": alice, "bob": bob} {
		frame := client.next(t, name+" freshness error frame")
		fresh, ok := frame.(DeliveryLiveFreshness)
		if !ok {
			t.Fatalf("%s frame = %+v, want DeliveryLiveFreshness", name, frame)
		}
		if !equalEventTimes(fresh.Freshness.LastEventAt, eventAt[name]) {
			t.Fatalf("%s freshness last_event_at = %v, want %v", name, fresh.Freshness.LastEventAt, eventAt[name])
		}
		if !equalStringPointers(fresh.Freshness.LastError, wantError[name]) {
			t.Fatalf("%s freshness last_error = %q, want %q", name, deref(fresh.Freshness.LastError), deref(wantError[name]))
		}
	}

	raw = "GitHub 503 while reading " + hidden
	if err := delivery.RecordReconcileError(t.Context(), database.Pool, raw); err != nil {
		t.Fatalf("record second reconcile error with unchanged fixed projection: %v", err)
	}
	hub.waitFreshnessHeard(t, "hub heard 503 reconcile error", func(heard deliveryFreshnessHeard) bool {
		return heard.lastError != nil && strings.Contains(*heard.lastError, "503")
	})
	requireLiveFreshnessError(t, alice, &raw, "alice's second error")
	sendMarker(t, alice)
	sendMarker(t, bob)

	if err := delivery.MarkPullRequestUnfetchable(t.Context(), database.Pool, hiddenPR.Repo, hiddenPR.Number, "gone"); err != nil {
		t.Fatalf("mark hidden PR unfetchable: %v", err)
	}
	hub.passQuiet(t)
	var aliceSawHiddenUnfetchable bool
	for !aliceSawHiddenUnfetchable {
		frame := alice.next(t, "alice update after hidden PR became unfetchable")
		if fresh, ok := frame.(DeliveryLiveFreshness); ok {
			if !equalEventTimes(fresh.Freshness.LastEventAt, eventAt["alice"]) {
				t.Fatalf("alice freshness last_event_at = %v, want %v", fresh.Freshness.LastEventAt, eventAt["alice"])
			}
			if fresh.Freshness.UnfetchableCount != 1 {
				t.Fatalf("alice unfetchable_count = %d, want 1", fresh.Freshness.UnfetchableCount)
			}
			aliceSawHiddenUnfetchable = true
		}
	}
	hub.settlePastQuiet(t)
	sendMarker(t, bob)

	bobFresh := rig.dialBuild(t, "dev", asUser("bob"))
	bobFresh.send(t, deliverySubscribe("timeline", view))
	bobSnap := bobFresh.snapshot(t, "timeline")
	requireLiveFreshnessBody(t, bobSnap.Body, &fixed, true, nil, "new outsider snapshot with error")
	var snapFresh struct {
		Freshness delivery.DeliveryFreshnessView `json:"freshness"`
	}
	if err := json.Unmarshal(bobSnap.Body, &snapFresh); err != nil {
		t.Fatalf("decode bob snapshot freshness: %v", err)
	}
	if snapFresh.Freshness.UnfetchableCount != 0 {
		t.Fatalf("new outsider snapshot unfetchable_count = %d, want 0", snapFresh.Freshness.UnfetchableCount)
	}
	verdictFrame := bobFresh.next(t, "new outsider freshness verdict")
	verdict, ok := verdictFrame.(DeliveryLiveFreshness)
	if !ok || verdict.Freshness.UnfetchableCount != 0 || verdict.Freshness.LastEventAt != nil || !equalStringPointers(verdict.Freshness.LastError, &fixed) {
		t.Fatalf("new outsider freshness verdict = %+v, want unfetchable_count=0, last_event_at=nil, fixed error", verdictFrame)
	}

	if err := delivery.MarkPullRequestUnfetchable(t.Context(), database.Pool, publicPR.Repo, publicPR.Number, "gone"); err != nil {
		t.Fatalf("mark public PR unfetchable: %v", err)
	}
	hub.passQuiet(t)
	for name, want := range map[string]struct {
		client *socketClient
		count  int
	}{
		"bob":   {client: bob, count: 1},
		"alice": {client: alice, count: 2},
	} {
		for {
			frame := want.client.next(t, name+" freshness after visible PR became unfetchable")
			if fresh, ok := frame.(DeliveryLiveFreshness); ok {
				if !equalEventTimes(fresh.Freshness.LastEventAt, eventAt[name]) {
					t.Fatalf("%s freshness last_event_at = %v, want %v", name, fresh.Freshness.LastEventAt, eventAt[name])
				}
				if fresh.Freshness.UnfetchableCount != want.count {
					t.Fatalf("%s unfetchable_count = %d, want %d", name, fresh.Freshness.UnfetchableCount, want.count)
				}
				break
			}
		}
	}

	if err := delivery.RecordReconcileSuccess(t.Context(), database.Pool, clock.Now()); err != nil {
		t.Fatalf("clear reconcile error: %v", err)
	}
	for name, client := range map[string]*socketClient{"alice": alice, "bob": bob} {
		requireLiveFreshnessError(t, client, nil, name+" cleared error verdict")
	}
}

func TestScopedDeliveryEpochEndInvalidatesCachedAndQueuedViewsWithSameViewerKey(t *testing.T) {
	t.Parallel()
	for name, noticeLost := range map[string]bool{"with_its_notice": false, "with_its_notice_lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scopedDeliveryEpochEndInvalidatesViews(t, noticeLost)
		})
	}
}

func scopedDeliveryEpochEndInvalidatesViews(t *testing.T, noticeLost bool) {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	held := &heldWrites{}
	opened := noonToday()
	clock := clocktest.New(opened)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: clock,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, held.listen)
	hub := rig.hubOnClock(clock)
	public := createPlainIssue(t, rig.handler, "OPEN")
	createPlainIssue(t, rig.handler, "VAULT")
	hideSocketProject(t, rig)
	seedHubSettings(t, database)

	if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: plannerSessionID, Person: "bob", Broker: true,
	}); err != nil {
		t.Fatalf("record initial unplaced session use: %v", err)
	}
	pr1 := hubPR(1, clock.Now().Add(-4*time.Hour))
	pr1.IssueKey = &public
	pr1.Sessions = []string{plannerSessionID}
	upsertPR(t, database, pr1)
	if !noticeLost {
		notices.run(t)
	}

	view := timelineRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")
	bob := rig.dialBuild(t, "dev", asUser("bob"))
	alice := rig.dialBuild(t, "dev", asUser("alice"))
	sockets := rig.sockets(t, 2)
	var bobSocket *liveSocket
	for _, s := range sockets {
		if s.caller.ID == "bob" {
			bobSocket = s
		}
	}
	if bobSocket == nil {
		t.Fatal("could not locate bob's liveSocket")
	}

	bob.send(t, deliverySubscribe("timeline", view))
	bobSnap := bob.snapshot(t, "timeline")
	if !strings.Contains(string(bobSnap.Body), plannerSessionID) {
		t.Fatalf("bob initial timeline snapshot omitted visible session %s: %s", plannerSessionID, bobSnap.Body)
	}
	hub.settleConnected(t)

	alice.send(t, deliverySubscribe("timeline", view))
	aliceSnap := alice.snapshot(t, "timeline")
	if !strings.Contains(string(aliceSnap.Body), plannerSessionID) {
		t.Fatalf("alice initial timeline snapshot omitted session %s: %s", plannerSessionID, aliceSnap.Body)
	}
	alice.next(t, "alice initial verdict")
	hub.settlePastQuiet(t)

	beforeViewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob viewer before session placement: %v", err)
	}
	beforeKey := socketViewerKey(beforeViewer)

	held.hold(t)
	pr2 := hubPR(2, clock.Now().Add(-3*time.Hour))
	pr2.IssueKey = &public
	upsertPR(t, database, pr2)
	hub.passQuiet(t)
	waitUntil(t, "blocker write held on bob's socket", func() bool {
		return held.waiting.Load() > 0
	})

	pr3 := hubPR(3, clock.Now().Add(-2*time.Hour))
	pr3.IssueKey = &public
	pr3.Sessions = []string{plannerSessionID}
	upsertPR(t, database, pr3)
	hub.passQuiet(t)
	waitUntil(t, "session-bearing delivery frame queued on bob's socket behind blocker", func() bool {
		return len(bobSocket.queue) > 0
	})

	epoch := rig.served.socketAccess.Epoch()
	if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: plannerSessionID, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true,
	}); err != nil {
		t.Fatalf("place session in private VAULT: %v", err)
	}
	if noticeLost {
		refresh := opened.Add(socketAccessRefreshInterval)
		awaitArmedAt(t, clock, "the socket access refresh", refresh)
		hub.clock.Set(refresh)
		awaitArmedAt(t, clock, "the socket access refresh after this one", refresh.Add(socketAccessRefreshInterval))
	} else {
		testwait.Receive(t, "session-access notice ending socket epoch", epoch)
	}

	afterViewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob viewer after session placement: %v", err)
	}
	if afterKey := socketViewerKey(afterViewer); afterKey != beforeKey {
		t.Fatalf("bob socketViewerKey changed from %q to %q; test requires unchanged viewer key", beforeKey, afterKey)
	}

	held.release()
	hub.passQuiet(t)

	var bobRefreshed DeliveryLiveSnapshot
	for {
		frame := bob.next(t, "bob refreshed timeline snapshot after epoch ended")
		if _, ok := frame.(DeliveryLiveFreshness); ok {
			continue
		}
		switch got := frame.(type) {
		case DeliveryLiveSnapshot:
			if strings.Contains(string(got.Body), plannerSessionID) {
				t.Fatalf("bob received stale snapshot containing hidden session %s: %s", plannerSessionID, got.Body)
			}
			bobRefreshed = got
		case DeliveryLiveDelta:
			raw, _ := json.Marshal(got)
			if strings.Contains(string(raw), plannerSessionID) {
				t.Fatalf("bob received stale queued delta containing hidden session %s: %s", plannerSessionID, raw)
			}
			continue
		default:
			t.Fatalf("unexpected frame on bob socket: %+v", frame)
		}
		break
	}
	if _, ok := bobRefreshed.Revs.Items["prs"]["acme/widgets#3"]; !ok {
		t.Fatalf("bob refreshed snapshot omitted visible acme/widgets#3: %v", bobRefreshed.Revs.Items["prs"])
	}

	bobNew := rig.dialBuild(t, "dev", asUser("bob"))
	bobNew.send(t, deliverySubscribe("timeline", view))
	newSnap := bobNew.snapshot(t, "timeline")
	if strings.Contains(string(newSnap.Body), plannerSessionID) {
		t.Fatalf("new outsider subscription got cached body containing hidden session %s: %s", plannerSessionID, newSnap.Body)
	}
	bobNew.next(t, "bobNew initial verdict")

	aliceNew := rig.dialBuild(t, "dev", asUser("alice"))
	aliceNew.send(t, deliverySubscribe("timeline", view))
	aliceNewSnap := aliceNew.snapshot(t, "timeline")
	if !strings.Contains(string(aliceNewSnap.Body), plannerSessionID) {
		t.Fatalf("authorized owner lost visible session %s: %s", plannerSessionID, aliceNewSnap.Body)
	}

	if err := bob.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := alice.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := aliceNew.conn.Close(); err != nil {
		t.Fatal(err)
	}
	hub.settlePastQuiet(t)

	refreshMark := hub.mark()
	refreshStarted := time.Now()
	rig.served.socketAccess.Invalidate()
	hub.waitFor(t, refreshMark, "single open timeline recompute on refresh", func(note deliveryHubNote) bool {
		return note.what == "recompute end" && strings.HasPrefix(note.view, deliveryLiveTimeline+"|")
	})
	refreshElapsed := time.Since(refreshStarted)
	hub.settlePastQuiet(t)
	recomputes := hub.count(refreshMark, func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && strings.HasPrefix(note.view, deliveryLiveTimeline+"|")
	})
	t.Logf("one open timeline view on access refresh: recomputes=%d duration=%s", recomputes, refreshElapsed)
	if recomputes != 1 {
		t.Fatalf("timeline recomputes on single access refresh = %d, want 1", recomputes)
	}
	sendMarker(t, bobNew)
}

func TestLegionViewsDoNotRecomputeOnEpochEndWithSameViewerKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	clock := clocktest.New(noonToday())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	issues := make([]string, 10)
	issues[0] = createPlainIssue(t, rig.handler, "OPEN")
	for i := range issues[1:] {
		issues[i+1] = createProjectIssue(t, rig.handler, "OPEN", "Issue "+strconv.Itoa(i+2), "Plan")
	}
	createPlainIssue(t, rig.handler, "VAULT")
	hideSocketProject(t, rig)
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.internal:13370")
	seedLegionRead(t, database, "OPEN", clock.Now().Add(-time.Minute), "")
	for _, key := range issues {
		seedLegionObservation(t, database, "OPEN", key, legion.FieldPhase, `"implementing"`, clock.Now().Add(-time.Hour))
	}

	bob := rig.dialBuild(t, "dev", asUser("bob"))
	for i, key := range issues {
		sub := "issue-" + strconv.Itoa(i)
		bob.send(t, deliverySubscribe(sub, legionIssueSubscription(key)))
		bob.snapshot(t, sub)
	}
	hub.settleConnected(t)
	hub.settlePastQuiet(t)

	start := hub.mark()
	for range 10 {
		rig.served.socketAccess.Invalidate()
		hub.settlePastQuiet(t)
	}
	if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: plannerSessionID, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true,
	}); err != nil {
		t.Fatalf("record new session use: %v", err)
	}
	rig.served.socketAccess.Invalidate()
	hub.settlePastQuiet(t)

	bobSecond := rig.dialBuild(t, "dev", asUser("bob"))
	bobSecond.send(t, deliverySubscribe("cached-0", legionIssueSubscription(issues[0])))
	bobSecond.snapshot(t, "cached-0")
	hub.settlePastQuiet(t)

	if n := hub.count(start, func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && strings.HasPrefix(note.view, legionIssueView+"|")
	}); n != 0 {
		t.Fatalf("10 open legion_issue views recomputed %d times across 10 refreshes and 1 new session, want 0", n)
	}
	sendMarker(t, bob)
}

func TestLiveDeliveryLogHeadUsesReadersVisibleChangesAcrossDeliveryAndLegionViews(t *testing.T) {
	t.Parallel()
	t.Run("scoped_hides_hidden_change_seq_and_time_and_resumes", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		t0 := noonToday()
		clock := clocktest.New(t0)
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		hub := rig.hubOnClock(clock)
		public := createPlainIssue(t, rig.handler, "OPEN")
		hidden := createPlainIssue(t, rig.handler, "VAULT")
		hideSocketProject(t, rig)
		seedHubSettings(t, database)
		nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.internal:13370")
		seedLegionRead(t, database, "OPEN", t0.Add(-time.Minute), "")
		seedLegionObservation(t, database, "OPEN", public, legion.FieldPhase, `"admitted"`, t0.Add(-time.Hour))

		visiblePR := hubPR(1, t0.Add(-3*time.Hour))
		visiblePR.IssueKey = &public
		upsertPR(t, database, visiblePR)
		visibleHead, err := delivery.ChangesHead(t.Context(), database.Pool)
		if err != nil || visibleHead.Seq == 0 || visibleHead.At == nil {
			t.Fatalf("read visible head: %+v %v", visibleHead, err)
		}

		hiddenPR := hubPR(2, t0.Add(-2*time.Hour))
		hiddenPR.IssueKey = &hidden
		upsertPR(t, database, hiddenPR)
		realHead, err := delivery.ChangesHead(t.Context(), database.Pool)
		if err != nil || realHead.Seq <= visibleHead.Seq || realHead.At == nil {
			t.Fatalf("read real head after hidden change: real=%+v visible=%+v err=%v", realHead, visibleHead, err)
		}

		requireHead := func(client *socketClient, sub string, view DeliveryLiveView, want delivery.ChangeCursor) DeliveryLiveSnapshot {
			t.Helper()
			client.send(t, deliverySubscribe(sub, view))
			snap := client.snapshot(t, sub)
			if snap.Seq != strconv.FormatInt(want.Seq, 10) || snap.ChangedAt == nil || !snap.ChangedAt.Equal(*want.At) {
				t.Fatalf("%s snapshot seq=%q changed_at=%v; want seq=%d at=%v", sub, snap.Seq, snap.ChangedAt, want.Seq, *want.At)
			}
			return snap
		}
		requireHeadBeside := func(client *socketClient, want delivery.ChangeCursor) {
			t.Helper()
			for sub, view := range map[string]DeliveryLiveView{
				"measures": measuresRange(t0.Add(-48*time.Hour), t0.Add(3*time.Hour), ""), "pipeline": livePipelineView(nil),
			} {
				requireHead(client, sub, view, want)
				client.next(t, "the verdict after "+sub)
			}
		}
		view := timelineRange(t0.Add(-48*time.Hour), t0.Add(3*time.Hour), "")
		bob := rig.dialBuild(t, "dev", asUser("bob"))
		timelineSnap := requireHead(bob, "timeline", view, visibleHead)
		hub.settleConnected(t)
		requireHead(bob, "board", legionView("OPEN"), visibleHead)
		bob.next(t, "bob verdict after board")
		requireHead(bob, "issue", legionIssueSubscription(public), visibleHead)
		bob.next(t, "bob verdict after issue")
		bobBeside := rig.dialBuild(t, "dev", asUser("bob"))
		requireHeadBeside(bobBeside, visibleHead)

		alice := rig.dialBuild(t, "dev", asUser("alice"))
		requireHead(alice, "timeline", view, realHead)
		alice.next(t, "alice initial verdict")
		requireHeadBeside(alice, realHead)
		hub.settlePastQuiet(t)

		// Another hidden PR change leaves outsider's visible head unchanged and sends no frame.
		hiddenPR2 := hubPR(3, t0.Add(-90*time.Minute))
		hiddenPR2.IssueKey = &hidden
		upsertPR(t, database, hiddenPR2)
		hub.passQuiet(t)
		hub.settlePastQuiet(t)
		sendMarker(t, bob)
		sendMarker(t, bobBeside)

		// Resuming with the older visible position while hidden changes sit ahead still works.
		resumeRaw, err := json.Marshal(DeliveryLiveResume{Seq: timelineSnap.Seq, Revs: timelineSnap.Revs})
		if err != nil {
			t.Fatal(err)
		}
		resumed := rig.dialBuild(t, "dev", asUser("bob"))
		resumed.send(t, LiveSubscribe{
			Type: "subscribe", Sub: "timeline",
			View:   LiveView{DeliveryLiveView: view},
			Resume: resumeRaw,
		})
		resumed.next(t, "resumed initial verdict")
		sendMarker(t, resumed)

		// Now a visible PR changes: both seq and changed_at move for the outsider.
		visiblePR2 := hubPR(4, t0.Add(-time.Hour))
		visiblePR2.IssueKey = &public
		upsertPR(t, database, visiblePR2)
		nextVisibleHead, err := delivery.ChangesHead(t.Context(), database.Pool)
		if err != nil || nextVisibleHead.Seq <= realHead.Seq || nextVisibleHead.At == nil {
			t.Fatalf("read head after visible PR #4: %+v %v", nextVisibleHead, err)
		}
		hub.passQuiet(t)
		for name, client := range map[string]*socketClient{"bob": bob, "resumed": resumed} {
			for {
				frame := client.next(t, name+" delta after visible PR #4")
				if _, ok := frame.(DeliveryLiveFreshness); ok {
					continue
				}
				delta, ok := frame.(DeliveryLiveDelta)
				if !ok || delta.Sub != "timeline" {
					t.Fatalf("%s unexpected frame = %+v", name, frame)
				}
				if delta.Seq != strconv.FormatInt(nextVisibleHead.Seq, 10) || delta.ChangedAt == nil || !delta.ChangedAt.Equal(*nextVisibleHead.At) {
					t.Fatalf("%s delta seq=%q changed_at=%v; want seq=%d at=%v",
						name, delta.Seq, delta.ChangedAt, nextVisibleHead.Seq, *nextVisibleHead.At)
				}
				if !slices.Contains(liveUpsertIDs(t, delta, "prs"), "acme/widgets#4") {
					t.Fatalf("%s delta omitted visible PR #4: %+v", name, delta)
				}
				break
			}
		}
		hub.settlePastQuiet(t)
		requireHeadBeside(rig.dialBuild(t, "dev", asUser("bob")), nextVisibleHead)
	})

	t.Run("all_public_control_sends_real_head", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		t0 := noonToday()
		clock := clocktest.New(t0)
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		rig.hubOnClock(clock)
		public := createPlainIssue(t, rig.handler, "OPEN")
		seedHubSettings(t, database)

		pr := hubPR(1, t0.Add(-time.Hour))
		pr.IssueKey = &public
		upsertPR(t, database, pr)
		head, err := delivery.ChangesHead(t.Context(), database.Pool)
		if err != nil || head.At == nil {
			t.Fatalf("read delivery change head: %+v, %v", head, err)
		}

		bob := rig.dialBuild(t, "dev", asUser("bob"))
		bob.send(t, deliverySubscribe("timeline", timelineRange(t0.Add(-48*time.Hour), t0.Add(time.Hour), "")))
		snap := bob.snapshot(t, "timeline")
		if snap.Seq != strconv.FormatInt(head.Seq, 10) || snap.ChangedAt == nil || !snap.ChangedAt.Equal(*head.At) {
			t.Fatalf("all-public snapshot seq=%q changed_at=%v, want real head seq=%d at=%v",
				snap.Seq, snap.ChangedAt, head.Seq, *head.At)
		}
	})
}

func TestOutsiderMatchesNoPrivateDatabaseOnDeliveryCountsAndLogHead(t *testing.T) {
	t.Parallel()
	t0 := noonToday()
	stampedAt := t0.Add(-30 * time.Minute).Truncate(time.Microsecond)

	runOn := func(t *testing.T, withHidden bool) (seq string, changedAt *time.Time, unfetchable int) {
		t.Helper()
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		clock := clocktest.New(t0)
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		rig.hubOnClock(clock)
		public := createPlainIssue(t, rig.handler, "OPEN")
		var hidden string
		if withHidden {
			hidden = createPlainIssue(t, rig.handler, "VAULT")
			hideSocketProject(t, rig)
		}
		seedHubSettings(t, database)

		publicPR := hubPR(1, t0.Add(-3*time.Hour))
		publicPR.IssueKey = &public
		publicPR.Partial = true
		upsertPR(t, database, publicPR)
		if err := delivery.MarkPullRequestUnfetchable(t.Context(), database.Pool, publicPR.Repo, publicPR.Number, "gone"); err != nil {
			t.Fatalf("mark public PR unfetchable: %v", err)
		}
		if _, err := database.Pool.Exec(t.Context(), `update delivery_changes set at = $1`, stampedAt); err != nil {
			t.Fatalf("stamp visible change time: %v", err)
		}

		if withHidden {
			hiddenPR := hubPR(2, t0.Add(-2*time.Hour))
			hiddenPR.IssueKey = &hidden
			hiddenPR.Partial = true
			upsertPR(t, database, hiddenPR)
			if err := delivery.MarkPullRequestUnfetchable(t.Context(), database.Pool, hiddenPR.Repo, hiddenPR.Number, "gone"); err != nil {
				t.Fatalf("mark hidden PR unfetchable: %v", err)
			}
		}

		bob := rig.dialBuild(t, "dev", asUser("bob"))
		bob.send(t, deliverySubscribe("timeline", timelineRange(t0.Add(-48*time.Hour), t0.Add(time.Hour), "")))
		snap := bob.snapshot(t, "timeline")
		var body struct {
			Freshness delivery.DeliveryFreshnessView `json:"freshness"`
		}
		if err := json.Unmarshal(snap.Body, &body); err != nil {
			t.Fatalf("decode snapshot freshness: %v", err)
		}
		return snap.Seq, snap.ChangedAt, body.Freshness.UnfetchableCount
	}

	gotSeq, gotAt, gotUnfetchable := runOn(t, true)
	wantSeq, wantAt, wantUnfetchable := runOn(t, false)
	if gotSeq != wantSeq {
		t.Fatalf("outsider seq with hidden rows = %q, clean all-public DB = %q", gotSeq, wantSeq)
	}
	if (gotAt == nil) != (wantAt == nil) || (gotAt != nil && !gotAt.Equal(*wantAt)) {
		t.Fatalf("outsider changed_at with hidden rows = %v, clean all-public DB = %v", gotAt, wantAt)
	}
	if gotUnfetchable != wantUnfetchable || gotUnfetchable != 1 {
		t.Fatalf("outsider unfetchable_count with hidden rows = %d, clean all-public DB = %d (want 1)", gotUnfetchable, wantUnfetchable)
	}
}
