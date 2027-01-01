package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestHeartbeatKVWritesPerHeartbeat(t *testing.T) {
	t.Parallel()
	const (
		sessionCount = 20
		roleHolders  = 18
		unchangedFor = 35 * time.Minute
		instance     = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	)
	heartbeat := contracts.SessionHeartbeat
	sessionOf := func(index int) string { return fmt.Sprintf("ses_heartbeat_%02d", index) }
	roleOf := func(index int) string { return fmt.Sprintf("heartbeat-role-%02d", index) }

	fake := clocktest.New(time.Now().Truncate(time.Millisecond))
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	harness := newListenerDeliveryHarnessWith(t, client, []store.OpenOption{store.WithClock(fake.Now)}, session.WithSessionClock(fake.Now))
	rig := newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil)
	rig.deps.known = openKnownSessionsOn(t, client.Conn, fake.Now)
	holdRouteBounds(rig.deps)
	rig.deps.clock = clocktest.WithNow(rig.deps.clock, fake.Now)
	keepPresence(t, rig)
	holdRigDeliveryBounds(t, rig)
	relay := relayRigOver(t, rig, url, relayPauseFirst, relayPauseMax, nil)
	relay.relays.clock = newRelayBounds()
	relay.relays.setOwned(endlessTerm())
	registry := rig.harness.registry

	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	lastSeq := func(bucket string) uint64 {
		t.Helper()
		info, err := js.StreamInfo("KV_" + bucket)
		if err != nil {
			t.Fatalf("stream info of bucket %s: %v", bucket, err)
		}
		return info.State.LastSeq
	}
	type bucketWrites struct{ sessions, interests, known, roles, presence uint64 }
	written := func() bucketWrites {
		t.Helper()
		return bucketWrites{lastSeq(bus.SessionBucket), lastSeq(bus.InterestBucket), lastSeq(bus.KnownSessionBucket), lastSeq(bus.RoleClaimBucket), lastSeq(native.PresenceBucket)}
	}
	type answer struct {
		sessionID string
		recorder  *httptest.ResponseRecorder
	}
	round := func() {
		t.Helper()
		answers := make(chan answer, sessionCount)
		for index := range sessionCount {
			sessionID := sessionOf(index)
			body := fmt.Sprintf(`{"session_id":%q,"dir":"/work/%s","topics":["notifications.team.heartbeat"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"},"title":"heartbeat %02d","client_instance_id":%q}`, sessionID, sessionID, index, instance)
			go func() {
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
				answers <- answer{sessionID: sessionID, recorder: recorder}
			}()
		}
		for range sessionCount {
			got := testwait.Receive(t, fmt.Sprintf("the answers of a round's %d registrations", sessionCount), answers)
			if got.recorder.Code != http.StatusOK {
				t.Fatalf("subscribe %s: status %d, body %s", got.sessionID, got.recorder.Code, got.recorder.Body.String())
			}
		}
	}

	ctx := testwait.Context(t)
	sessionIDs := make([]string, 0, sessionCount)
	for index := range sessionCount {
		sessionIDs = append(sessionIDs, sessionOf(index))
		if index >= roleHolders {
			continue
		}
		claim := store.RoleClaimRequest{SessionID: sessionOf(index), MachineID: "test-machine", ClientInstanceID: instance, Role: roleOf(index)}
		if _, _, err := registry.SetRoleWithPrevious(ctx, claim); err != nil {
			t.Fatalf("claim %s for %s: %v", roleOf(index), sessionOf(index), err)
		}
	}
	fake.Advance(heartbeat)
	round()
	registered := fake.Now()
	awaitPulled(t, rig.consumers, sessionIDs)

	var total bucketWrites
	var deviations []string
	rounds := 0
	before := written()
	for elapsed := time.Duration(0); elapsed < unchangedFor; elapsed += heartbeat {
		fake.Advance(heartbeat)
		round()
		after := written()
		moved := bucketWrites{after.sessions - before.sessions, after.interests - before.interests, after.known - before.known, after.roles - before.roles, after.presence - before.presence}
		since := fake.Now().Sub(registered)
		t.Logf("round %s after the first registration: session writes=%d interest writes=%d known-session writes=%d role writes=%d presence writes=%d",
			since, moved.sessions, moved.interests, moved.known, moved.roles, moved.presence)
		if moved.sessions != sessionCount || moved.interests != 0 || moved.known != 0 || moved.presence != sessionCount {
			deviations = append(deviations, fmt.Sprintf("%s: %d session, %d interest, %d known-session, %d presence writes", since, moved.sessions, moved.interests, moved.known, moved.presence))
		}
		total = bucketWrites{total.sessions + moved.sessions, total.interests + moved.interests, total.known + moved.known, total.roles + moved.roles, total.presence + moved.presence}
		rounds++
		before = after
	}
	if last := fake.Now().Sub(registered); last <= store.InterestRefreshAge || last <= session.KnownSessionRefreshAge {
		t.Fatalf("the last round came %s after the first registration, not past store.InterestRefreshAge (%s) and session.KnownSessionRefreshAge (%s): the test reads no heartbeat the full path would rewrite the row and the record for",
			last, store.InterestRefreshAge, session.KnownSessionRefreshAge)
	}

	counted := float64(sessionCount * rounds)
	interestRate := float64(total.interests) / counted
	sessionRate := float64(total.sessions) / counted
	knownRate := float64(total.known) / counted
	roleRate := float64(total.roles) / counted
	presenceRate := float64(total.presence) / counted
	t.Logf("over %d rounds: interest writes/heartbeat=%.2f session writes/heartbeat=%.2f known-session writes/heartbeat=%.2f role writes/heartbeat=%.2f (%.2f per held role) presence writes/heartbeat=%.2f total=%.2f",
		rounds, interestRate, sessionRate, knownRate, roleRate, float64(total.roles)/float64(roleHolders*rounds), presenceRate, interestRate+sessionRate+knownRate+roleRate+presenceRate)
	if total.sessions != uint64(counted) {
		t.Errorf("session bucket took %d writes over %v heartbeats, want one per heartbeat; rounds that moved otherwise: %v", total.sessions, counted, deviations)
	}
	if total.presence != uint64(counted) {
		t.Errorf("presence bucket took %d writes over %v heartbeats, want one per heartbeat; rounds that moved otherwise: %v", total.presence, counted, deviations)
	}
	if total.interests != 0 {
		t.Errorf("interest bucket took %d writes over %v identical heartbeats, want none: a heartbeat that changes nothing writes no interest row, even past store.InterestRefreshAge (%v); rounds that moved otherwise: %v",
			total.interests, counted, store.InterestRefreshAge, deviations)
	}
	if total.known != 0 {
		t.Errorf("known-session bucket took %d writes over %v identical heartbeats, want none: a heartbeat that changes nothing writes no known-session record, even past session.KnownSessionRefreshAge (%v); rounds that moved otherwise: %v",
			total.known, counted, session.KnownSessionRefreshAge, deviations)
	}
}
