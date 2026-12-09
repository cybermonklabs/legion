package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestHeartbeatKVWritesPerHeartbeat counts the KV writes one heartbeat costs. N sessions, each
// holding one role claimed by the process its registrations name, send M identical POST
// /v1/interests/subscribe calls (same topics, dir, client instance and listener machine every
// time), the N of each round at once, through the listener's real /v1 routes on a real
// nats-server, and the test reads how far the interest, session and role buckets' streams moved
// over the M-1 heartbeats after each session's first registration. It logs all three rates and
// asserts two of them: the session row is written once per heartbeat, which a heartbeat always
// does, and the interest row not at all, since every heartbeat here lands well inside
// store.InterestRefreshAge of the registration that wrote the row. A regression of the skip on the
// route path (subscribeHandler through store.Registry.UpsertWithin) fails this test, where it was
// only logged.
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
	// The interest and role claim registry stamps and judges each interest row on a clock that
	// stands where the row's first write was stamped (store.WithClock), so every heartbeat below is
	// inside store.InterestRefreshAge of that write however long a loaded machine takes over the
	// rounds. Its own timers (store.WithTimerClock) run on the routes' clock, bounds, a
	// clocktest.Held fake nothing moves (onStillClock), so the tries of each claim below and of
	// each claim the routes make end only where their caller's context does, at the shared
	// give-up.
	bounds := clocktest.Held()
	harness := newListenerDeliveryHarnessWith(t, setupPublishTestClient(t),
		[]store.OpenOption{store.WithClock(clocktest.New(time.Now()).Now), store.WithTimerClock(bounds)})
	registry, sessions := harness.registry, harness.sessions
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
	// sessions live already, start none. withRoleClaimDrain holds its bounds on a clock nothing
	// moves, as onStillClock holds the routes' on bounds.
	deps := onStillClock(withRoleClaimDrain(t, &listenerDeps{client: harness.client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}), bounds)
	registerV1Routes(routes, deps, "test-machine", logging.NewWithWriter("test", io.Discard))

	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	// The stream reads below wait for the server's answer as long as the shared wait does
	// (testnats.MaxWait), not nats.go's own five seconds, which a loaded machine can pass.
	js, err := conn.JetStream(testnats.MaxWait(t))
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
	interestsBefore, sessionsBefore, rolesBefore := lastSeq(bus.InterestBucket), lastSeq(bus.SessionBucket), lastSeq(bus.RoleClaimBucket)
	for range heartbeats - 1 {
		round()
	}
	interestWrites := lastSeq(bus.InterestBucket) - interestsBefore
	sessionWrites := lastSeq(bus.SessionBucket) - sessionsBefore
	roleWrites := lastSeq(bus.RoleClaimBucket) - rolesBefore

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
}
