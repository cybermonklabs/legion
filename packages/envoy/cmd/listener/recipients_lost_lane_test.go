package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The legacy subject stays in these fixtures as a negative control alongside an active follow.
const (
	lostLaneRole    = "legion-pub-controller"
	lostLane        = "notifications.legion.pub.controller"
	lostLaneAmbient = "notifications.team.pub-takeover"
	lostLaneSender  = "ses_lost_lane_sender"
)

// newLostLaneRig is newRelayRig with the known-session store the publish route counts its
// recipients from, as main wires the route with every store open, its routes' bounds held on a
// clock nothing moves (holdRouteBounds), the bounds of its delivery configuration held the same
// way (holdRigDeliveryBounds) before the relays take their copy of it, and the relays' own bounds
// on a clock whose Now stands still (newRelayBounds), so a claim's takeover record, its pass and
// its handover, and a relay's copy and its receipts, are answered by the bus and never by a bound
// a loaded machine outlasted. Its bus client waits for each request a row needs answered until the
// test's give-up, with its own bounds held (heldClient). It returns once the registry's caches are
// ready (store.Registry.WaitForCacheReady), the gate the listener's own start runs, with the test
// binary's deadline as that wait's only bound (testwait.Context).
func newLostLaneRig(t *testing.T) *relayRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	consumers := newSessionConsumerRigOn(t, client, url)
	consumers.deps.known = openKnownSessionsOn(t, client.Conn, time.Now)
	consumers.deps.confirmed = newConfirmedRecord(t)
	holdRouteBounds(consumers.deps)
	holdRigDeliveryBounds(t, consumers)
	rig := startUnownedRelayRig(t, consumers, url, nil)
	// Set before the binding starts the first relay.
	rig.relays.clock = newRelayBounds()
	rig.relays.setOwned(true)
	if err := rig.harness.registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	return rig
}

// storeRawRow writes sessionID's interest row with topics added to whatever row the bucket holds,
// straight into the bucket, as an earlier build's write left a row (no write of this build stores
// a topic the session's filter would drop), and waits until the registry's copy, which the count
// reads, holds it (testwait.Until, whose failure prints the topics the copy held last). A session
// with no row is given one stamped now on the wall clock, which is at or ahead of the still clock
// the delivery harness under newRelayRig and newKnownSessionRig judges rows by
// (listenerDeliveryHarness.sessionClock), so the row reads fresh there: an age below zero is below
// InterestRefreshAge too.
func storeRawRow(t *testing.T, registry *store.Registry, client *bus.Client, sessionID string, topics ...string) {
	t.Helper()
	row, _, err := registry.RefreshAt(testwait.Context(t), sessionID)
	if err != nil {
		row = store.Interest{SessionID: sessionID, MachineID: "test-machine", UpdatedAt: time.Now().UnixMilli()}
	}
	row.Topics = append(row.Topics, topics...)
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode %s's row: %v", sessionID, err)
	}
	interests, err := client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if _, err := interests.Put(sessionID, value); err != nil {
		t.Fatalf("store %s's row naming %v: %v", sessionID, topics, err)
	}
	testwait.Until(t, "the registry's copy to hold "+sessionID+"'s row as stored", func() ([]string, bool) {
		cached, ok := registry.Cached(sessionID)
		return cached.Topics, ok && !slices.ContainsFunc(topics, func(topic string) bool { return !slices.Contains(cached.Topics, topic) })
	})
}

// rebuildFilter has sessionID's relay start again, which filters its consumer on its stored row
// (sessionRelays.storedFilter, storedRowFilter): the filter a session's consumer carries after a
// listener restart, whatever filter its registration set. It holds the session's consumer lock
// while it asks for the restart, waits until the restart waits for that lock (two users of it),
// lets it go, and waits until the restart is done with it (none), each through the shared wait
// (testwait.Until), whose failure prints the count of users it read last.
func rebuildFilter(t *testing.T, rig *relayRig, sessionID string) {
	t.Helper()
	locks := &rig.deps.consumers.locks
	usersReach := func(n int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d callers to hold or wait for the consumer lock of %s", n, sessionID), func() (int, bool) {
			users := lockUsers(locks, sessionID)
			return users, users == n
		})
	}
	unlock := locks.lock(sessionID)
	rig.relays.registered(sessionID, true, rig.deps.consumers.mark())
	usersReach(2)
	unlock()
	usersReach(0)
}

// claimThroughRoute claims role for sessionID through POST /v1/roles/set, a hard claim, as a
// Legion controller claims its role: the path a takeover takes in production.
func claimThroughRoute(t *testing.T, rig *relayRig, sessionID, role string) {
	t.Helper()
	rig.post(t, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"`+role+`"}`)
}

// laneNotice is a publish response and the subject the test published on.
type laneNotice struct {
	topic      string
	status     int
	body       string
	recipients *int
	connected  *int
	eventID    string
}

// This helper exercises the ordinary publish route rather than calling its count directly.
func publishLaneNotice(t *testing.T, rig *relayRig) laneNotice {
	t.Helper()
	return publishRecipientNotice(t, rig, lostLane)
}

func publishRecipientNotice(t *testing.T, rig *relayRig, topic string) laneNotice {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"topic":          topic,
		"message":        "a recipient count control",
		"source":         "agent",
		"source_session": lostLaneSender,
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", string(body)))
	notice := laneNotice{topic: topic, status: recorder.Code, body: recorder.Body.String()}
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the publish answer %s: %v", notice.body, err)
	}
	notice.recipients, notice.connected, notice.eventID = answer.Recipients, answer.RecipientsConnected, answer.EventID
	if notice.status != 200 || notice.eventID == "" {
		t.Fatalf("the publish on %s answered %d %s, want 200 with the stored envelope", topic, notice.status, notice.body)
	}
	return notice
}

func publishActiveControllerRole(t *testing.T, rig *relayRig) string {
	t.Helper()
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	body := fmt.Sprintf(`{"topic":%q,"source":"dispatch","message":"A person's message to the role.","payload":"{\"event\":{\"type\":\"message.created\",\"actor\":{\"kind\":\"user\",\"id\":\"ada@example.com\"}}}","dispatch_post":{"kind":"message","id":"00000000-0000-4000-8000-000000000001"}}`, contracts.RoleTopicPrefix+lostLaneRole)
	request := postJSON("/v1/messages/publish", body)
	answer := httptest.NewRecorder()
	rig.mux.ServeHTTP(answer, request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal)))
	var message listenerwire.PublishResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &message); answer.Code != http.StatusOK || err != nil || message.EventID == "" {
		t.Fatalf("publish to the active role returned %d %s, %v; want 200 and an event ID", answer.Code, answer.Body, err)
	}
	return message.EventID
}

// requireNoticeCounts fails unless the publish counted wantTotal recipients, wantConnected of
// them running now.
func requireNoticeCounts(t *testing.T, notice laneNotice, wantTotal, wantConnected int) {
	t.Helper()
	if notice.recipients == nil || notice.connected == nil || *notice.recipients != wantTotal || *notice.connected != wantConnected {
		t.Fatalf("the publish on %s answered %s, want recipients %d and recipients_connected %d", notice.topic, notice.body, wantTotal, wantConnected)
	}
}

// receivedNotice reports whether sessionID's stand-in received the notice stored under eventID.
// It stores a message on the session's own agent subject after the notice and reads frames until
// that one arrives: a consumer relays in stream order, so a consumer holding the notice relays it
// first. The session's own message is the row's liveness control: a stand-in it never reaches
// proves nothing about the notice, and fails the row as UNKNOWN. Each frame is waited for through
// the shared wait (testwait.Receive).
func receivedNotice(t *testing.T, rig *relayRig, standIn *sessionStandIn, sessionID, eventID string) bool {
	t.Helper()
	own := storeControllerHumanFrame(t, rig.harness.client, contracts.LegacyAgentSubject(sessionID))
	received := false
	for {
		frame := testwait.Receive(t, fmt.Sprintf("UNKNOWN: %s's own message %s to reach its stand-in, without which its relay was not live and the notice's absence proves nothing", sessionID, own.EventID), standIn.frames)
		switch frame.item.EventID {
		case eventID:
			received = true
		case own.EventID:
			return received
		}
	}
}

// Neither an old row nor a remembered registration can make the retired lane deliver.
// A saved ambient follow is counted and delivered only when the session is not the controller.
func TestAPublishOnALaneNoConsumerFiltersOnCountsNoRecipient(t *testing.T) {
	t.Parallel()
	t.Run("a current controller does not receive its old lane or saved ambient follow", func(t *testing.T) {
		t.Parallel()
		rig := newLostLaneRig(t)
		const sessionID = "ses_lost_lane_held"
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", lostLaneAmbient))
		control := publishRecipientNotice(t, rig, lostLaneAmbient)
		requireNoticeCounts(t, control, 1, 1)
		if !receivedNotice(t, rig, standIn, sessionID, control.eventID) {
			t.Fatal("the ordinary subscriber did not receive its ambient follow")
		}
		claimThroughRoute(t, rig, sessionID, lostLaneRole)
		storeRawRow(t, rig.harness.registry, rig.harness.client, sessionID, lostLane)
		rebuildFilter(t, rig, sessionID)
		requireFilters(t, rig.sessionConsumerRig, sessionID)
		for _, topic := range []string{lostLane, lostLaneAmbient} {
			notice := publishRecipientNotice(t, rig, topic)
			requireNoticeCounts(t, notice, 0, 0)
			if receivedNotice(t, rig, standIn, sessionID, notice.eventID) {
				t.Fatalf("the controller received %s", topic)
			}
		}
	})
	t.Run("an earlier build's row holds the lane and no claim names the session", func(t *testing.T) {
		t.Parallel()
		rig := newLostLaneRig(t)
		const sessionID = "ses_lost_lane_never_claimed"
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		storeRawRow(t, rig.harness.registry, rig.harness.client, sessionID, lostLane)
		rebuildFilter(t, rig, sessionID)
		requireFilters(t, rig.sessionConsumerRig, sessionID)
		notice := publishLaneNotice(t, rig)
		requireNoticeCounts(t, notice, 0, 0)
		if receivedNotice(t, rig, standIn, sessionID, notice.eventID) {
			t.Fatalf("%s, which holds no claim of %s, received the notice on its lane", sessionID, lostLaneRole)
		}
	})
	t.Run("a former controller's saved follow returns without registering", func(t *testing.T) {
		t.Parallel()
		rig := newLostLaneRig(t)
		const sessionID = "ses_lost_lane_taken_over"
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", lostLaneAmbient))
		claimThroughRoute(t, rig, sessionID, lostLaneRole)
		requireFilters(t, rig.sessionConsumerRig, sessionID)
		claimRoles(t, rig.harness.registry, "ses_lost_lane_new_holder", lostLaneRole)
		rebuildFilter(t, rig, sessionID)
		requireFilters(t, rig.sessionConsumerRig, sessionID, lostLaneAmbient)
		notice := publishRecipientNotice(t, rig, lostLaneAmbient)
		requireNoticeCounts(t, notice, 1, 1)
		if !receivedNotice(t, rig, standIn, sessionID, notice.eventID) {
			t.Fatalf("the former controller did not receive its saved follow %s", lostLaneAmbient)
		}
		requireNoticeCounts(t, publishLaneNotice(t, rig), 0, 0)
	})
}

// A remembered legacy follow is never counted. A stopped controller becomes a recipient of
// its saved ambient follow as soon as another session takes the role, even while disconnected.
func TestAStoppedFormerHolderIsNoRecipientOfItsLostLane(t *testing.T) {
	t.Parallel()
	for _, takenOver := range []bool{false, true} {
		name := "control: its claim still stands"
		if takenOver {
			name = "another session took the role through the claim route"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLostLaneRig(t)
			const sessionID, next = "ses_lost_lane_stopped", "ses_lost_lane_next"
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", lostLaneAmbient))
			claimRoles(t, rig.harness.registry, sessionID, lostLaneRole)
			storeRawRow(t, rig.harness.registry, rig.harness.client, sessionID, lostLane)
			recordFollowedTopics(t.Context(), rig.deps, sessionID, nil, rig.harness.config.logger)
			rig.deregister(t, sessionID, "")
			if record, ok := rig.deps.known.Get(sessionID); !ok || !slices.Contains(record.Topics, lostLane) || !slices.Contains(record.Topics, lostLaneAmbient) {
				t.Fatalf("UNKNOWN: the stopped %s's known-session record is %+v (%t), not one naming %s, so the row tests nothing", sessionID, record, ok, lostLane)
			}
			if takenOver {
				rig.subscribe(t, consumerRegistration(next, "epoch-1"))
				claimThroughRoute(t, rig, next, lostLaneRole)
			}
			requireNoticeCounts(t, publishLaneNotice(t, rig), 0, 0)
			want := 0
			if takenOver {
				want = 1
			}
			requireNoticeCounts(t, publishRecipientNotice(t, rig, lostLaneAmbient), want, 0)
		})
	}
}

// A takeover re-filters both consumers before answering. The saved ambient topic reaches the
// former holder and an active role message reaches the new holder, without either registering again.
func TestATakeoverNarrowsTheFormerHoldersFilterAtOnce(t *testing.T) {
	t.Parallel()
	for _, takenOver := range []bool{false, true} {
		name := "control: no takeover"
		if takenOver {
			name = "another session takes the role by a hard claim"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLostLaneRig(t)
			const former, next = "ses_takeover_former", "ses_takeover_next"
			formerStandIn := startSessionStandIn(t, rig.url, former, answerDone)
			rig.subscribe(t, consumerRegistration(former, "epoch-1", lostLaneAmbient))
			claimThroughRoute(t, rig, former, lostLaneRole)
			requireFilters(t, rig.sessionConsumerRig, former)
			if !takenOver {
				notice := publishRecipientNotice(t, rig, lostLaneAmbient)
				requireNoticeCounts(t, notice, 0, 0)
				if receivedNotice(t, rig, formerStandIn, former, notice.eventID) {
					t.Fatalf("the controller %s received its saved ambient follow", former)
				}
				if !receivedNotice(t, rig, formerStandIn, former, publishActiveControllerRole(t, rig)) {
					t.Fatalf("the controller %s did not receive its role message", former)
				}
				return
			}
			nextStandIn := startSessionStandIn(t, rig.url, next, answerDone)
			rig.subscribe(t, consumerRegistration(next, "epoch-1", lostLaneAmbient))
			claimThroughRoute(t, rig, next, lostLaneRole)
			requireFilters(t, rig.sessionConsumerRig, former, lostLaneAmbient)
			requireFilters(t, rig.sessionConsumerRig, next)
			if record, ok := rig.deps.known.Get(former); !ok || !slices.Contains(record.Topics, lostLaneAmbient) {
				t.Fatalf("the takeover lost the former holder's saved follow: %+v (%t)", record, ok)
			}
			notice := publishRecipientNotice(t, rig, lostLaneAmbient)
			requireNoticeCounts(t, notice, 1, 1)
			if !receivedNotice(t, rig, formerStandIn, former, notice.eventID) || receivedNotice(t, rig, nextStandIn, next, notice.eventID) {
				t.Fatal("the ambient topic must reach the former holder alone")
			}
			roleEvent := publishActiveControllerRole(t, rig)
			if !receivedNotice(t, rig, nextStandIn, next, roleEvent) || receivedNotice(t, rig, formerStandIn, former, roleEvent) {
				t.Fatal("the role message must reach the current holder alone")
			}
		})
	}
}

// If the former holder's session lock remains held, the claim route returns within its budget.
// The former holder's filter stays restricted and the listener reports what it could not confirm.
func TestATakeoverThatLeavesTheFormerHoldersFilterSaysSo(t *testing.T) {
	// Not parallel: it requires the claim to answer within 1 s past sendRequestBudget (3.5 s),
	// the budget its narrowing waits out on the former holder's lock.
	const message = "listener role takeover could not confirm the former holder's consumer filter"
	for _, held := range []bool{false, true} {
		name := "control: the former holder's lock is free"
		if held {
			name = "a registration holds the former holder's lock through the claim"
		}
		t.Run(name, func(t *testing.T) {
			rig := newLostLaneRig(t)
			const former, next = "ses_takeover_said_former", "ses_takeover_said_next"
			rig.subscribe(t, consumerRegistration(former, "epoch-1", lostLaneAmbient))
			claimThroughRoute(t, rig, former, lostLaneRole)
			requireFilters(t, rig.sessionConsumerRig, former)
			rig.subscribe(t, consumerRegistration(next, "epoch-1"))
			if !held {
				claimThroughRoute(t, rig, next, lostLaneRole)
				if lines := rig.logLines(t, message, former); len(lines) != 0 {
					t.Fatalf("a takeover that restored the former holder's filter logged %v", lines)
				}
				requireFilters(t, rig.sessionConsumerRig, former, lostLaneAmbient)
				return
			}
			// The lock is let go 2 s past the route's budget whatever the claim does, so a
			// narrowing that waits on it with no bound answers late rather than never.
			var once sync.Once
			unlock := rig.deps.consumers.locks.lock(former)
			release := func() { once.Do(unlock) }
			timer := time.AfterFunc(sendRequestBudget+2*time.Second, release)
			defer timer.Stop()
			// The claim's budget on the real clock is this row's verdict, a bound on a production
			// budget, so this claim's routes run on the real clock; every call before it ran on
			// the rig's held clock.
			rig.deps.clock, rig.deps.consumers.clock = nil, nil
			started := time.Now()
			claimThroughRoute(t, rig, next, lostLaneRole)
			took := time.Since(started)
			filters := rig.filters(t, former)
			release()
			if took > sendRequestBudget+time.Second {
				t.Errorf("the claim was answered %s after it was sent, outside the %s route budget", took, sendRequestBudget)
			} else if slices.Contains(filters, lostLaneAmbient) {
				t.Fatalf("the former holder regained %s while its session lock was still held: %v", lostLaneAmbient, filters)
			}
			rig.requireOneLogLine(t, "WARN", message, former, map[string]any{
				"role":                lostLaneRole,
				"claimant_session_id": next,
			})
		})
	}
}

func TestAPublishLeavesCountsOutWhenTheControllerClaimViewCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	rig.deps.confirmed = newConfirmedRecord(t)
	rig.subscribe(t, consumerRegistration("ses_unread_controller_audience", "epoch-1", lostLaneAmbient))
	requireNoticeCounts(t, publishRecipientNotice(t, rig, lostLaneAmbient), 1, 1)
	refuseRoleClaimView(t, rig.harness.registry)
	if notice := publishRecipientNotice(t, rig, lostLaneAmbient); notice.recipients != nil || notice.connected != nil {
		t.Fatalf("a publish whose matched follower's claims were unreadable answered %s, want neither count", notice.body)
	}
	requireNoticeCounts(t, publishLaneNotice(t, rig), 0, 0)
	requireNoticeCounts(t, publishRecipientNotice(t, rig, "notifications.team.pub-no-followers"), 0, 0)
}
