package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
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
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
	openHubRepository(t, database)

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
	// Measures name no pull request, so the mark below changes nothing in this body but its freshness.
	measures := measuresRange(clock.Now().Add(-48*time.Hour), clock.Now(), "")
	bobFresh.send(t, deliverySubscribe("measures", measures))
	bobFresh.snapshot(t, "measures")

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
	bobLater := rig.dialBuild(t, "dev", asUser("bob"))
	bobLater.send(t, deliverySubscribe("measures", measures))
	if err := json.Unmarshal(bobLater.snapshot(t, "measures").Body, &snapFresh); err != nil {
		t.Fatalf("decode the freshness of bob's later measures: %v", err)
	}
	if snapFresh.Freshness.UnfetchableCount != 1 {
		t.Fatalf("measures opened after the visible PR became unfetchable got unfetchable_count = %d, want 1", snapFresh.Freshness.UnfetchableCount)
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
	// Bob's view read after the next pull request would hold both, and nothing would be queued behind its one frame.
	waitUntil(t, "a blocker write held on both sockets", func() bool {
		return held.waiting.Load() == 2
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
	rig.served.socketAccess.Invalidate()
	waitUntil(t, "the open timeline held for the new epoch", func() bool {
		hub.hub.mu.Lock()
		defer hub.hub.mu.Unlock()
		for _, open := range hub.hub.generation.views {
			if open.staleEpoch() {
				return false
			}
		}
		return true
	})
	hub.settlePastQuiet(t)
	if n := hub.count(refreshMark, recomputeBegin("")); n != 0 {
		t.Fatalf("an access refresh at which nothing changed cost %d recomputes, want none", n)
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
		openHubRepository(t, database)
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
		// Its run names no pull request, so the row has no project, and only the repository's own rule hides it.
		seedExec(t, database, "a repository that VAULT alone opens", `update projects set default_repo = 'acme/closed' where key = 'VAULT'`)
		seedExec(t, database, "a change of its run", `insert into delivery_changes (kind, repo, ref) values ('run', 'acme/closed', '77')`)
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

// hiddenRowsChange names the values that a reader inside the hidden project reads otherwise, so that an equal answer
// for the outsider is not one of a value that the hidden rows never touch.
var hiddenRowsChange = []string{
	"the start of a replay", "the issues whose role nobody holds", "the route of an issue", "Legion's blocked issues",
	"timeline.position", "timeline.prs", "timeline.session_groups", "timeline.freshness", "timeline.measures",
	"measures.position", "measures.measures", "measures.unowned_p0", "pipeline.position", "pipeline.pr_checks",
	"legion.header", "legion.columns", "legion_issue.state", "legion_issue.read",
	"the recipients of a write", "the badge of a push",
}

var observedAtMember = regexp.MustCompile(`,"observed_at":(null|"[^"]*")`)

func TestOutsiderMatchesNoPrivateDatabaseOnDeliveryCountsAndLogHead(t *testing.T) {
	t.Parallel()
	const insider, outsider = "alice", "bob"
	t0 := noonToday()
	hidden := readBesideHiddenRows(t, t0, true, outsider, insider)
	clean := readBesideHiddenRows(t, t0, false, outsider)
	for _, value := range slices.Sorted(maps.Keys(clean[outsider])) {
		if got, want := hidden[outsider][value], clean[outsider][value]; got != want {
			t.Errorf("%s of the outsider differs:\nwith the hidden rows:    %s\nwithout the hidden rows: %s", value, got, want)
		}
	}
	for value := range hidden[outsider] {
		if _, held := clean[outsider][value]; !held {
			t.Errorf("the outsider reads %s only beside the hidden rows: %s", value, hidden[outsider][value])
		}
	}
	for _, value := range hiddenRowsChange {
		if got, held := hidden[insider][value]; !held || got == hidden[outsider][value] {
			t.Errorf("%s is the same inside the hidden project (read: %t), so the hidden rows do not test it: %s", value, held, got)
		}
	}
}

// readBesideHiddenRows answers what each login reads of a database whose visible rows are always the same. The hidden
// rows come after them, so that both logs give the visible ones the same positions.
func readBesideHiddenRows(t *testing.T, t0 time.Time, withHidden bool, logins ...string) map[string]map[string]string {
	t.Helper()
	const openAgent, vaultAgent, silentAgent, heldRole = "session-of-open", "session-of-the-vault", "session-of-the-vault-long-silent", "reviewer"
	agents := map[string][]string{openAgent: {}}
	if withHidden {
		agents[vaultAgent], agents[silentAgent] = []string{heldRole}, []string{}
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row := func(id string) map[string]any {
			state, lastSeen := "live", t0
			if id == silentAgent {
				state, lastSeen = "unresponsive", t0.Add(-48*time.Hour)
			}
			return map[string]any{"session_id": id, "title": "An agent", "state": state, "last_seen": lastSeen.UnixMilli(),
				"roles": agents[id], "capabilities": []string{"btw", "steer"}, "topics": []string{"notifications.dispatch.issue.OPEN.>"}, "updated_at": t0.UnixMilli()}
		}
		role, ofRole := strings.CutPrefix(r.URL.Path, "/v1/roles/")
		id, ofAgent := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		switch {
		case r.URL.Path == "/v1/sessions" || r.URL.Path == "/v1/interests/":
			rows := []map[string]any{}
			for id := range agents {
				rows = append(rows, row(id))
			}
			WriteJSON(w, http.StatusOK, rows)
		case ofAgent && agents[id] != nil:
			WriteJSON(w, http.StatusOK, row(id))
		case ofRole && withHidden && role == heldRole:
			WriteJSON(w, http.StatusOK, listenerwire.RoleHolder{Role: role, Holder: vaultAgent, HolderState: "live"})
		case ofRole:
			WriteJSON(w, http.StatusNotFound, listenerwire.RoleRefusal{Error: "no holder for role " + role, Reason: "unclaimed"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	clock := clocktest.New(t0)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, envoyURL: listener.URL, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	rig.served.rosters.ttl = 0
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: database}, ids)
	}
	rig.hubOnClock(clock)

	create := func(fields map[string]any) string {
		t.Helper()
		return requireCreatedIssue(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", fields, "alice")).Key
	}
	use := func(session, project string) {
		t.Helper()
		if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{Session: session, Person: "alice", Project: project, Broker: true}); err != nil {
			t.Fatalf("record the use of %s: %v", session, err)
		}
	}
	mergedPR := func(number int, issue string, unfetchable bool, sessions ...string) {
		t.Helper()
		pr := hubPR(number, t0.Add(-3*time.Hour))
		pr.IssueKey, pr.Partial, pr.Sessions = &issue, unfetchable, sessions
		upsertPR(t, database, pr)
		if unfetchable {
			if err := delivery.MarkPullRequestUnfetchable(t.Context(), database.Pool, pr.Repo, pr.Number, "gone"); err != nil {
				t.Fatalf("mark #%d unfetchable: %v", number, err)
			}
		}
	}
	failedChecks := func(number int, issue, job string) {
		t.Helper()
		seedExec(t, database, "the head of a pull request", `insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
			values ('acme/widgets', $1, repeat(($1 % 10)::text, 40), 'open', $2, $3)`, number, issue, t0)
		readHeadWords(t, database, number)
		started := t0.Add(-3 * time.Hour)
		seedPipelineRun(t, database.Pool, delivery.DeliveryRun{
			RunID: int64(number), Kind: delivery.DeliveryRunKindPRChecks, StartedAt: started, CreatedAt: &started, CompletedAt: new(started.Add(time.Hour)),
			Conclusion: new(delivery.DeliveryRunConclusionFailure), Event: new("pull_request"), PRNumber: &number,
		}, []pipelineFixtureJob{{name: job, conclusion: "failure", start: started, end: started.Add(time.Hour)}})
	}
	working := func(issue string) {
		t.Helper()
		seedLegionObservation(t, database, "OPEN", issue, legion.FieldPhase, `"implementing"`, t0.Add(-time.Hour))
		seedLegionObservation(t, database, "OPEN", issue, legion.FieldSlot, "1", t0.Add(-time.Hour))
	}
	ifHidden := func(rows ...string) []string {
		if !withHidden {
			return nil
		}
		return rows
	}

	createTestProject(t, rig.handler, "OPEN")
	routed := create(map[string]any{"project": "OPEN", "title": "A routed issue"})
	claimed := create(map[string]any{"project": "OPEN", "title": "A claimed issue"})
	urgent := create(map[string]any{"project": "OPEN", "title": "An urgent issue that nobody owns", "priority": 0})
	queued := create(map[string]any{"project": "OPEN", "title": "An issue in the waiting line"})
	held := create(map[string]any{"project": "OPEN", "title": "An issue behind another one"})
	requireTaken(t, "route the issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+routed,
		map[string]string{"route": "role:" + heldRole}, "alice"), http.StatusOK)
	seedExec(t, database, "claim the issue", `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = $3 where key = $1`,
		claimed, silentAgent, t0.Add(-time.Hour))
	use(openAgent, "OPEN")
	seedHubSettings(t, database)
	openHubRepository(t, database)
	mergedPR(1, routed, true)
	mergedPR(2, routed, false, openAgent)
	mergedPR(3, routed, false, ifHidden(vaultAgent)...)
	failedChecks(4, routed, "the visible job")
	createSessionGroup(t, database, "The crew of OPEN", openAgent)
	seedExec(t, database, "date the visible group", `update delivery_session_groups set created_at = $1, updated_at = $1`, t0.Add(-time.Hour))
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.internal:13370")
	seedLegionRead(t, database, "OPEN", t0.Add(-2*time.Hour), "")
	for _, issue := range []string{urgent, queued, held} {
		working(issue)
	}
	seedExec(t, database, "date the visible changes", `update delivery_changes set at = $1`, t0.Add(-30*time.Minute))
	visibleHead, err := delivery.ChangesHead(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the head of the visible changes: %v", err)
	}
	since := eventHead(t, database)
	seedEvents(t, database, routed, 1, 0)

	admission := map[string]any{"cap": 3, "p0Holders": 1, "active": []string{urgent}, "trees": []string{urgent, queued, held}, "waiting": []string{queued}}
	if withHidden {
		createTestProject(t, rig.handler, "VAULT")
		secret := create(map[string]any{"project": "VAULT", "title": "A hidden urgent issue", "priority": 0})
		secretQueued := create(map[string]any{"project": "VAULT", "title": "A hidden issue in the waiting line"})
		hideSocketProject(t, rig)
		use(vaultAgent, "VAULT")
		use(silentAgent, "VAULT")
		mergedPR(5, secret, true, vaultAgent)
		failedChecks(6, secret, "the hidden job")
		createSessionGroup(t, database, "The crew of VAULT", vaultAgent)
		// The change of a session group names no issue, so every reader sees it in the log, on purpose.
		seedExec(t, database, "take the hidden group's change from the log", `delete from delivery_changes where kind = 'session_group' and seq > $1`, visibleHead.Seq)
		working(secret)
		legionExec(t, database, `insert into legion_reads (project, read_at, ok, bytes, kind, projects) values ('OPEN', $1, true, 512, 'events', array['VAULT'])`, t0.Add(-time.Minute))
		admission = map[string]any{
			"cap": 3, "p0Holders": 2, "active": []string{secret, urgent}, "trees": []string{secret, urgent, queued, held},
			"waiting": []string{secretQueued, queued}, "blocked": []map[string]any{{"issue": held, "blockedBy": []string{secret}}},
		}
		seedExec(t, database, "questions on a hidden issue", `insert into asks (issue_key, author, question, asked_of)
			select $1, '{"kind":"user","id":"alice"}', 'A hidden question', login from unnest(array['alice', 'bob']) login`, secret)
		seedEvents(t, database, secret, 17, 1<<20)
	}
	encoded, err := json.Marshal(admission)
	if err != nil {
		t.Fatal(err)
	}
	seedLegionObservation(t, database, "OPEN", legion.AdmissionKey, legion.FieldAdmission, string(encoded), t0.Add(-time.Hour))

	readings := map[string]map[string]string{}
	for _, login := range logins {
		read := map[string]string{}
		readings[login] = read
		start := subscribeEventsStart(t, rig.dialBuild(t, "dev", asUser(login)), "events", &since)
		read["the start of a replay"] = fmt.Sprintf("where it was asked: %t, complete: %t", start.Since == strconv.FormatInt(since, 10), start.ReplayComplete)

		client := rig.dialBuild(t, "dev", asUser(login))
		for name, view := range map[string]DeliveryLiveView{
			"timeline":     timelineRange(t0.Add(-48*time.Hour), t0.Add(time.Hour), ""),
			"measures":     measuresRange(t0.Add(-48*time.Hour), t0.Add(time.Hour), ""),
			"pipeline":     livePipelineView(&t0),
			"legion":       legionView("OPEN"),
			"legion_issue": legionIssueSubscription(queued),
		} {
			client.send(t, deliverySubscribe(name, view))
			snapshot := snapshotPastFreshness(t, client, login+"'s "+name)
			read[name+".position"] = fmt.Sprintf("%s at %s", snapshot.Seq, snapshot.ChangedAt)
			var members map[string]json.RawMessage
			if err := json.Unmarshal(snapshot.Body, &members); err != nil {
				t.Fatalf("decode %s's %s: %v", login, name, err)
			}
			for member, value := range members {
				read[name+"."+member] = uuidPattern.ReplaceAllString(string(value), "<id>")
			}
		}

		get := func(path string) *httptest.ResponseRecorder {
			t.Helper()
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		}
		route := decodeBody[struct {
			Reach model.IssueRouteReach `json:"reach"`
		}](t, get("/api/v2/issues/"+routed+"?include=reach")).Reach
		read["the route of an issue"] = reachText(route.RouteStatus, route.RouteHolder)
		for value, filter := range map[string]string{"the issues whose role nobody holds": "route_status=no_holder", "the issues whose claim can be taken": "claim=takeable"} {
			rows, total := crossRankListed(t, get("/api/v2/issues?project=OPEN&"+filter))
			read[value] = fmt.Sprintf("%v of %d", slices.Sorted(slices.Values(crossRankRowKeys(rows))), total)
		}
		// The time of the record is null for everyone who misses a project, whatever the record holds.
		read["Legion's blocked issues"] = observedAtMember.ReplaceAllString(readingOf(get("/api/v2/legion/admission-blocks")), "")

		written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+routed+"/comments", map[string]any{"body": "The build is green."}, login)
		recipients := decodeBody[struct {
			Recipients model.WriteRecipients `json:"write_recipients"`
		}](t, written).Recipients
		if len(recipients.EventIDs) == 0 {
			t.Fatalf("%s's comment is answered %d %s, want the recipients of its event", login, written.Code, written.Body)
		}
		recipients.EventIDs = nil
		shown, err := json.Marshal(recipients)
		if err != nil {
			t.Fatal(err)
		}
		read["the recipients of a write"] = string(shown)
	}

	f := newPushTransportFixtureOn(t, database)
	owners := map[string]string{f.device.Endpoint: "bob", f.enroll("alice").Endpoint: "alice"}
	pushSQL(t, database, `insert into asks (issue_key, author, question, asked_of)
		select 'PUSH-1', '{"kind":"session","id":"session-asker"}', 'Can we publish?', login from unnest(array['alice', 'bob']) login`)
	f.start(f.config())
	f.clock.AwaitArmedAt(t, "both questions compared and sent", f.clock.Now().Add(time.Minute))
	for _, request := range f.service.Requests() {
		var message struct {
			AppBadge *int `json:"app_badge"`
		}
		if err := json.Unmarshal(request.Plaintext, &message); err != nil || message.AppBadge == nil {
			t.Fatalf("a push without a badge: %v: %s", err, request.Plaintext)
		}
		if read, held := readings[owners[request.Endpoint]]; held {
			read["the badge of a push"] = strconv.Itoa(*message.AppBadge)
		}
	}
	return readings
}
