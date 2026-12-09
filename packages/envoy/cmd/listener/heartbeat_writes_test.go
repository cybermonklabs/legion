package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestHeartbeatKVWritesPerHeartbeat counts the KV writes one heartbeat costs. N sessions, each
// holding one role claimed by the process its registrations name, send M identical POST
// /v1/interests/subscribe calls (same topics, dir, client instance and listener machine every
// time), the N of each round at once, through the listener's real /v1 routes on a real
// nats-server, and the test counts committed ordinary writes in the interest, session and role
// buckets over the M-1 heartbeats after each session's first registration. Only unique
// acknowledged canonical watcher markers are subtracted from the original raw sequence deltas.
// It logs all three rates and asserts two of them: one ordinary session write per heartbeat and
// no ordinary interest writes. The registry, session and route clocks share one held instant,
// preserving the within-InterestRefreshAge premise however long the machine takes.
//
// The role bucket's rate is measured and logged, not asserted: it is the price of a claim saying
// when its holder last answered for it (store.Registry.RenewRoleClaims, which subscribeHandler
// calls on every registration), one conditional write per heartbeat per role the session holds,
// and a number to read rather than a bound to hold. The read each renewal makes first costs no
// write and so moves no stream.
func TestHeartbeatKVWritesPerHeartbeat(t *testing.T) {
	t.Parallel()
	const (
		sessionCount = 20
		heartbeats   = 5
		// instance is the process every registration here states, the one each session's
		// claim names as its holder: a renewal moves only a claim naming the registering
		// process, so the cost this counts is a holder renewing its own claims.
		instance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	)
	sessionOf := func(index int) string { return fmt.Sprintf("ses_heartbeat_%02d", index) }
	roleOf := func(index int) string { return fmt.Sprintf("heartbeat-role-%02d", index) }
	uri := testnats.URL(t)
	observer := newKVEffectObserver(t, uri, bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket)
	// Preserve all three existing clients and their options. The read-only start check exposes
	// the otherwise private session-consumer handle; it changes no connection behavior.
	storeClient := setupPublishTestClient(t)
	routeClient := setupPublishTestClient(t)
	var consumerClient *bus.Client
	consumers := setupSessionConsumersWithOptions(t, nil, bus.WithStartCheck(func(client *bus.Client) error {
		consumerClient = client
		return nil
	}))
	observer.addPublisher(t, "stores", storeClient)
	observer.addPublisher(t, "routes", routeClient)
	observer.addPublisher(t, "session consumers", consumerClient)
	registryClock := clocktest.New(time.Now())
	registry, sessions := setupSessionsTestWithClient(t, storeClient, nil, nil,
		[]store.OpenOption{store.WithClock(registryClock.Now)}, session.WithSessionClock(registryClock.Now))
	ctx := testwait.Context(t)
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("interest cache not ready: %v", err)
	}
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("session cache not ready: %v", err)
	}
	routes := http.NewServeMux()
	// withRoleClaimDrain, because each session's first registration here makes it live and so
	// hands it the kept lane of the role whose claim record it read (runKeptRoleDrain). That
	// handover reads the empty lane and writes no bucket, and the heartbeats counted below, of
	// sessions live already, start none. Its bounds hold on a clock nothing moves
	// (holdDeliveryBounds), as the routes' do (holdRouteBounds).
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: routeClient, registry: registry, sessions: sessions, consumers: consumers}))
	deps.clock, consumers.clock = registryClock, registryClock
	holdDeliveryBounds(deps.delivery)
	registerV1Routes(routes, deps, "test-machine", logging.NewWithWriter("test", io.Discard))

	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	// round sends one registration of each session at once, each through the real routes on a
	// goroutine of its own, and waits for every answer, failing the test on any but 200. A
	// registration writes only keys of its own session - its session row, its interest row, the
	// claim of the one role it holds - so what a round writes, and each count below, is the same
	// whatever order its registrations land in.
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
				routes.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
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
	for index := range sessionCount {
		claim := store.RoleClaimRequest{SessionID: sessionOf(index), MachineID: "test-machine", ClientInstanceID: instance, Role: roleOf(index)}
		if _, err := registry.SetRoleWithPrevious(ctx, claim); err != nil {
			t.Fatalf("claim %s for %s: %v", roleOf(index), sessionOf(index), err)
		}
	}
	round()
	effects := observer.window(t, func() {
		for range heartbeats - 1 {
			round()
		}
	})
	effects.requireStableNonKV(t)
	if len(effects.NoReply) != 0 {
		t.Fatalf("heartbeat made no-reply application publications: %v", effects.NoReply)
	}
	interestWrites := uint64(len(effects.Writes["KV_"+bus.InterestBucket]))
	sessionWrites := uint64(len(effects.Writes["KV_"+bus.SessionBucket]))
	roleWrites := uint64(len(effects.Writes["KV_"+bus.RoleClaimBucket]))

	counted := float64(sessionCount * (heartbeats - 1))
	interestRate := float64(interestWrites) / counted
	sessionRate := float64(sessionWrites) / counted
	roleRate := float64(roleWrites) / counted
	t.Logf("interest writes/heartbeat=%.2f session writes/heartbeat=%.2f role writes/heartbeat=%.2f total=%.2f",
		interestRate, sessionRate, roleRate, interestRate+sessionRate+roleRate)
	if sessionWrites != uint64(counted) {
		t.Fatalf("session bucket took %d writes over %v heartbeats, want one per heartbeat", sessionWrites, counted)
	}
	if interestWrites != 0 {
		t.Fatalf("interest bucket took %d writes over %v identical heartbeats, want none: each one is inside store.InterestRefreshAge (%v) of the row's first write",
			interestWrites, counted, store.InterestRefreshAge)
	}

	// Counts alone cannot prove that a 200 registered the right sessions. Read the actual stored
	// records, and tie each session's last revision to its own acknowledged measured writes.
	interestsKV, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open stored interests: %v", err)
	}
	sessionsKV, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open stored sessions: %v", err)
	}
	rolesKV, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open stored role claims: %v", err)
	}
	for index := range sessionCount {
		sessionID := sessionOf(index)
		subject := "$KV." + bus.SessionBucket + "." + sessionID
		var writes int
		var last uint64
		for _, write := range effects.Writes["KV_"+bus.SessionBucket] {
			if write.Subject == subject {
				if write.Operation != "" {
					t.Fatalf("registration %s committed operation %q, want an ordinary PUT", sessionID, write.Operation)
				}
				writes++
				last = write.Sequence
			}
		}
		if writes != heartbeats-1 {
			t.Fatalf("session %s took %d ordinary writes, want %d measured heartbeats", sessionID, writes, heartbeats-1)
		}
		entry, err := sessionsKV.Get(sessionID)
		if err != nil {
			t.Fatalf("read stored registration %s: %v", sessionID, err)
		}
		var stored session.SessionEntry
		if err := json.Unmarshal(entry.Value(), &stored); err != nil {
			t.Fatalf("decode stored registration %s: %v", sessionID, err)
		}
		if entry.Revision() != last || entry.Revision() <= effects.Before["KV_"+bus.SessionBucket] ||
			stored.SessionID != sessionID || stored.MachineID != "test-machine" || stored.Dir != "/work/"+sessionID ||
			stored.Title != fmt.Sprintf("heartbeat %02d", index) || !stored.SelfSubscribed || stored.ClientInstanceID != instance ||
			stored.Delivery != session.DeliveryConsumer || stored.Epoch != "e" || stored.UpdatedAt != registryClock.Now().UnixMilli() {
			t.Fatalf("stored registration %s at revision %d (last acknowledged %d) does not carry its measured heartbeat: %+v", sessionID, entry.Revision(), last, stored)
		}
		interest, err := interestsKV.Get(sessionID)
		if err != nil {
			t.Fatalf("read stored interest %s: %v", sessionID, err)
		}
		var row store.Interest
		if err := json.Unmarshal(interest.Value(), &row); err != nil {
			t.Fatalf("decode stored interest %s: %v", sessionID, err)
		}
		if row.SessionID != sessionID || row.MachineID != "test-machine" || row.Dir != "/work/"+sessionID ||
			!slices.Contains(row.Topics, "notifications.team.heartbeat") || !slices.Contains(row.Topics, contracts.LegacyAgentSubject(sessionID)) ||
			row.UpdatedAt != registryClock.Now().UnixMilli() || interest.Revision() > effects.Before["KV_"+bus.InterestBucket] {
			t.Fatalf("stored interest %s at revision %d does not retain its successful first registration: %+v", sessionID, interest.Revision(), row)
		}
		role, err := rolesKV.Get(roleOf(index))
		if err != nil {
			t.Fatalf("read stored role %s: %v", roleOf(index), err)
		}
		var claim store.RoleClaim
		if err := json.Unmarshal(role.Value(), &claim); err != nil {
			t.Fatalf("decode stored role %s: %v", roleOf(index), err)
		}
		if claim.HolderSessionID != sessionID || claim.ClientInstanceID != instance {
			t.Fatalf("stored role %s lost its registering process: %+v", roleOf(index), claim)
		}
	}
}
