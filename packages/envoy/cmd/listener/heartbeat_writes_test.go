package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestHeartbeatKVWritesPerHeartbeat counts the KV writes one heartbeat costs. Twenty sessions,
// eighteen of them holding one role claimed by the process their registrations name, send
// identical POST /v1/interests/subscribe calls (same topics, dir, client instance and listener
// machine every time), the twenty of each round at once, one round every contracts.SessionHeartbeat
// of a fake clock for 35 fake minutes, through the listener's real /v1 routes on a real nats-server,
// on a listener that holds its machine's durable binding and relays each session it registers. The
// interest and role claim registry, the known-session store the routes read (listenerDeps.known)
// and the session registry stamp and judge every moment on that one fake (store.WithClock,
// session.WithKnownSessionClock, session.WithSessionClock), and the routes read their moments from
// it too (clocktest.WithNow), while every bound they arm stays on the clocks nothing moves that
// holdRouteBounds and holdDeliveryBounds give them, so a move of the fake ends no route's budget.
// The rounds run past both store.InterestRefreshAge and session.KnownSessionRefreshAge of the
// first registration, where the full path rewrites an unchanged interest row and known-session
// record.
//
// The test reads how far the session, interest and known-session buckets' streams moved over each
// round after the first, which registers every session in full. Each heartbeat after it changes
// nothing, so it writes the session entry once, by compare-and-swap, and neither the interest row
// nor the known-session record, however old they are: those are the full path's writes
// (store.Registry.UpsertPlanned through subscribeHandler, and
// session.KnownSessions.RecordRegistrationWithin through answerRegistration). A heartbeat that
// takes the full path past either age moves the bucket it rewrites, which fails this test.
//
// The role bucket's rate is measured and logged, not asserted: it is the price of a claim saying
// when its holder last answered for it (store.Registry.RenewRoleClaims, which a heartbeat calls on
// either path), one conditional write per heartbeat per role the session holds, and a number to
// read rather than a bound to hold. The read each renewal makes first costs no write and so moves
// no stream.
func TestHeartbeatKVWritesPerHeartbeat(t *testing.T) {
	t.Parallel()
	const (
		sessionCount = 20
		roleHolders  = 18
		unchangedFor = 35 * time.Minute
		// instance is the process every registration here states, the one each session's
		// claim names as its holder: a renewal moves only a claim naming the registering
		// process, so the cost this counts is a holder renewing its own claims.
		instance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	)
	heartbeat := contracts.SessionHeartbeat
	sessionOf := func(index int) string { return fmt.Sprintf("ses_heartbeat_%02d", index) }
	roleOf := func(index int) string { return fmt.Sprintf("heartbeat-role-%02d", index) }

	// Each round moves the fake a heartbeat before it, the first round included, so the moment a
	// route arms its budget at stays ahead of the machine's clock that the held bounds read: a
	// deadline armed for a moment behind it would end at once.
	fake := clocktest.New(time.Now().Truncate(time.Millisecond))
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	harness := newListenerDeliveryHarnessWith(t, client, []store.OpenOption{store.WithClock(fake.Now)}, session.WithSessionClock(fake.Now))
	rig := newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil)
	rig.deps.known = openKnownSessionsOn(t, client.Conn, fake.Now)
	holdRouteBounds(rig.deps)
	rig.deps.clock = clocktest.WithNow(rig.deps.clock, fake.Now)
	// Each session's first registration makes it live and so hands it the kept lane of the role
	// whose claim record it read (runKeptRoleDrain). That handover reads the empty lane and writes
	// no bucket, and the heartbeats counted below, of sessions live already, start none. Its bounds
	// hold on a clock nothing moves (holdRigDeliveryBounds), as the routes' do (holdRouteBounds).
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
	type bucketWrites struct{ sessions, interests, known, roles uint64 }
	written := func() bucketWrites {
		t.Helper()
		return bucketWrites{lastSeq(bus.SessionBucket), lastSeq(bus.InterestBucket), lastSeq(bus.KnownSessionBucket), lastSeq(bus.RoleClaimBucket)}
	}
	// round sends one registration of each session at once, each through the real routes on a
	// goroutine of its own, and waits for every answer, failing the test on any but 200. A
	// registration writes only keys of its own session - its session row, its interest row, its
	// known-session record, the claim of the one role it holds - so what a round writes, and each
	// count below, is the same whatever order its registrations land in.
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

	// The claims are taken before the first registration, so the role topic each one leaves on
	// its holder's interest record is written out by that registration, inside the first round
	// and before anything is counted: the heartbeats counted below are identical to each other.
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
	// Each session's relay reads its consumer as it starts; it has started once it pulls, so no
	// relay's start is still under way when the counted rounds begin.
	awaitPulled(t, rig.consumers, sessionIDs)

	var total bucketWrites
	var deviations []string
	rounds := 0
	before := written()
	for elapsed := time.Duration(0); elapsed < unchangedFor; elapsed += heartbeat {
		fake.Advance(heartbeat)
		round()
		after := written()
		moved := bucketWrites{after.sessions - before.sessions, after.interests - before.interests, after.known - before.known, after.roles - before.roles}
		since := fake.Now().Sub(registered)
		t.Logf("round %s after the first registration: session writes=%d interest writes=%d known-session writes=%d role writes=%d",
			since, moved.sessions, moved.interests, moved.known, moved.roles)
		if moved.sessions != sessionCount || moved.interests != 0 || moved.known != 0 {
			deviations = append(deviations, fmt.Sprintf("%s: %d session, %d interest, %d known-session writes", since, moved.sessions, moved.interests, moved.known))
		}
		total = bucketWrites{total.sessions + moved.sessions, total.interests + moved.interests, total.known + moved.known, total.roles + moved.roles}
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
	t.Logf("over %d rounds: interest writes/heartbeat=%.2f session writes/heartbeat=%.2f known-session writes/heartbeat=%.2f role writes/heartbeat=%.2f (%.2f per held role) total=%.2f",
		rounds, interestRate, sessionRate, knownRate, roleRate, float64(total.roles)/float64(roleHolders*rounds), interestRate+sessionRate+knownRate+roleRate)
	if total.sessions != uint64(counted) {
		t.Errorf("session bucket took %d writes over %v heartbeats, want one per heartbeat; rounds that moved otherwise: %v", total.sessions, counted, deviations)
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
