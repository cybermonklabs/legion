package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bindingRig is the collector of envoy_live_sessions and envoy_roles_held over a relay rig that
// does not hold its machine's binding yet: the relays' own holder of bind evidence, fixed at their
// start (startUnownedRelayRig), stamps its metric freshness on clock, a controlled clock nothing but
// the row moves, and met serves the two series as main registers them.
type bindingRig struct {
	relay         *relayRig
	holder        *bindEvidenceHolder
	clock         *clocktest.Fake
	contributions *bindingContributions
	met           *metrics.Registry
}

// bindingClockStart is where each row's metric clock starts.
var bindingClockStart = time.Unix(1_800_000_000, 0)

// The spec's bound is independent of the production constant.
const metricEvidenceTestBound = 90 * time.Second

func waitBindingFact(t *testing.T, what string, read func() (string, bool)) {
	t.Helper()
	var last string
	if !testwait.Holds(20*time.Second, 10*time.Millisecond, func() bool {
		var ok bool
		last, ok = read()
		return ok
	}) {
		t.Fatalf("%s: %s", what, last)
	}
}

func newBindingRig(t *testing.T) *bindingRig {
	t.Helper()
	relay := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(bindingClockStart)
	relay.relays.bindings.setMetricClock(fake)
	contributions := &bindingContributions{}
	contributions.relays.Store(relay.relays)
	met := metrics.New()
	registerBindingContributions(met, contributions.liveSessions, contributions.rolesHeld)
	return &bindingRig{relay: relay, holder: relay.relays.bindings, clock: fake, contributions: contributions, met: met}
}

// seed registers each session sessions names, of machine, plugin and version, in the rig's session
// registry, and gives it the roles roles names for it.
func (r *bindingRig) seed(t *testing.T, sessions []seededSession) {
	t.Helper()
	for _, s := range sessions {
		if err := r.relay.harness.sessions.Put(s.id, session.SessionEntry{MachineID: s.machine, Dir: "/binding/" + s.id, Plugin: s.plugin, PluginVersion: s.version}); err != nil {
			t.Fatalf("register %s: %v", s.id, err)
		}
		claimRoles(t, r.relay.harness.registry, s.id, s.roles...)
	}
}

// seededSession is one session a row registers.
type seededSession struct {
	id, machine, plugin, version string
	roles                        []string
}

// contribution is what the rig's collector serves at one collection: each envoy_live_sessions
// sample by its labels, and envoy_roles_held with whether it is served.
type contribution struct {
	live        map[string]float64
	roles       float64
	rolesServed bool
}

func (r *bindingRig) collect(t *testing.T) contribution {
	t.Helper()
	got := contribution{live: map[string]float64{}}
	text := string(r.met.Text("envoy_live_sessions", "envoy_roles_held"))
	for line := range strings.Lines(text) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		var parsed float64
		if _, err := fmt.Sscan(value, &parsed); err != nil {
			t.Fatalf("read the sample %q: %v", line, err)
		}
		switch {
		case strings.HasPrefix(key, "envoy_live_sessions{"):
			got.live[key] = parsed
		case key == "envoy_roles_held":
			got.roles, got.rolesServed = parsed, true
		default:
			t.Fatalf("the collector served a sample it does not own: %q", line)
		}
	}
	return got
}

// requireNone fails the row when the collector serves any sample of either series.
func (r *bindingRig) requireNone(t *testing.T, what string) {
	t.Helper()
	if got := r.collect(t); len(got.live) != 0 || got.rolesServed {
		t.Fatalf("%s: the collector served %+v, want no sample of either series", what, got)
	}
}

// requireContribution fails the row unless the collector serves exactly live and roles.
func (r *bindingRig) requireContribution(t *testing.T, what string, live map[string]float64, roles float64) {
	t.Helper()
	got := r.collect(t)
	if !got.rolesServed || got.roles != roles || len(got.live) != len(live) {
		t.Fatalf("%s: the collector served %+v, want live %v and roles %v", what, got, live, roles)
	}
	for series, want := range live {
		if got.live[series] != want {
			t.Fatalf("%s: %s = %v (all: %v), want %v", what, series, got.live[series], got.live, want)
		}
	}
}

// liveSeries is the sample of envoy_live_sessions for plugin and version.
func liveSeries(plugin, version string) string {
	return fmt.Sprintf(`envoy_live_sessions{plugin=%q,plugin_version=%q}`, plugin, version)
}

// bindingSessions are the sessions the binding rows seed: two of one plugin version and one of
// another on the rig's machine, holding three roles between them, and one of another machine, which
// holds a role too.
func bindingSessions(machine string) []seededSession {
	return []seededSession{
		{id: "ses_binding_a", machine: machine, plugin: "@sjawhar/pi-envoy", version: "11.0.0", roles: []string{"binding-role-one"}},
		{id: "ses_binding_b", machine: machine, plugin: "@sjawhar/pi-envoy", version: "11.0.0"},
		{id: "ses_binding_c", machine: machine, plugin: "@sjawhar/claude-envoy", version: "2.1.0", roles: []string{"binding-role-two", "binding-role-three"}},
		{id: "ses_binding_elsewhere", machine: "another-machine", plugin: "@sjawhar/pi-envoy", version: "11.0.0", roles: []string{"binding-role-four"}},
	}
}

// bindingLive is what the collector serves of bindingSessions on their machine.
var bindingLive = map[string]float64{
	liveSeries("@sjawhar/pi-envoy", "11.0.0"):    2,
	liveSeries("@sjawhar/claude-envoy", "2.1.0"): 1,
}

// The collector serves no live-session or role sample without positive binding evidence held by a
// process that holds the binding and has not begun to stop: a bare setOwned(true) with no evidence
// changes ownership as before and invents no freshness, and evidence with the binding not held
// serves nothing either. With fresh evidence and the binding held, it serves this machine's
// sessions by plugin and version and the roles they hold.
func TestBindingMetricContributionsRequireFreshOwnedEvidence(t *testing.T) {
	t.Parallel()

	t.Run("no evidence and a bare true", func(t *testing.T) {
		t.Parallel()
		rig := newBindingRig(t)
		rig.seed(t, bindingSessions(rig.relay.relays.machineID))
		rig.requireNone(t, "no evidence and the binding not held")
		rig.relay.relays.setOwned(true)
		if !rig.relay.relays.holdsBinding() {
			t.Fatal("setOwned(true) left the relays not holding the binding")
		}
		rig.requireNone(t, "a bare setOwned(true) with no evidence")
		if rig.holder.metricFresh() {
			t.Fatal("a bare setOwned(true) made metric freshness of no evidence")
		}
		// The evidence a bind publishes makes the contribution.
		rig.holder.acquire().bound("binding-own-subject")
		rig.requireContribution(t, "evidence published while the binding is held", bindingLive, 3)
	})

	t.Run("evidence with the binding not held", func(t *testing.T) {
		t.Parallel()
		rig := newBindingRig(t)
		rig.seed(t, bindingSessions(rig.relay.relays.machineID))
		rig.holder.acquire().bound("binding-own-subject")
		rig.requireNone(t, "evidence with the binding not held")
		rig.relay.relays.setOwned(true)
		rig.requireContribution(t, "evidence published before setOwned(true)", bindingLive, 3)
	})

	t.Run("stopping", func(t *testing.T) {
		t.Parallel()
		rig := newBindingRig(t)
		rig.seed(t, bindingSessions(rig.relay.relays.machineID))
		rig.holder.acquire().bound("binding-own-subject")
		rig.relay.relays.setOwned(true)
		rig.requireContribution(t, "before the stop", bindingLive, 3)
		stopping, stop := context.WithCancel(context.Background())
		rig.contributions.stopping.Store(&stopping)
		rig.requireContribution(t, "a stop not begun", bindingLive, 3)
		stop()
		rig.requireNone(t, "once the stop begins")
		if !rig.relay.relays.holdsBinding() {
			t.Fatal("the stop's begin changed the relays' ownership")
		}
	})
}

// The 90-second bound is read at each collection: evidence 89.999 s old serves its contribution and
// evidence 90 s old serves none, with no probe run and the relays' ownership unchanged.
func TestBindingMetricEvidenceExpiresAtCollectionTime(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	rig.holder.acquire().bound("binding-own-subject")
	rig.relay.relays.setOwned(true)
	rig.requireContribution(t, "evidence just published", bindingLive, 3)
	rig.clock.Advance(metricEvidenceTestBound - time.Millisecond)
	rig.requireContribution(t, "evidence a millisecond short of the bound", bindingLive, 3)
	rig.clock.Advance(time.Millisecond)
	rig.requireNone(t, "evidence at the bound")
	if !rig.relay.relays.holdsBinding() {
		t.Fatal("the evidence's expiry changed the relays' ownership")
	}
}

// heldInfoClient releases CONSUMER.INFO replies until hold stops its pump and waits for it to
// return. No in-flight release can accidentally pass the read the row then intends to hold.
type heldInfoClient struct {
	client *bus.Client
	relay  *testnats.ReplyHoldRelay
	stop   func()
}

func newHeldInfoClient(t *testing.T, consumer string) *heldInfoClient {
	t.Helper()
	held := &heldInfoClient{relay: testnats.StartReplyHoldRelay(t, testnats.URL(t), "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer)}
	held.stop = gaugeHeldPump(t, held.relay)
	client, err := bus.ConnectOwningStream([]string{held.relay.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	held.client = client
	bindBoundDurable(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	return held
}

// hold stops the pump and releases what it had held, so every CONSUMER.INFO answer from here on
// stays at the relay.
func (h *heldInfoClient) hold() {
	h.stop()
	_ = h.relay.Release()
}

// A durable probe whose ConsumerInfo read fails returns nil, as its health policy says, and its
// failed read renews no metric evidence: the stamp stays at the last positive read and expires 90
// s after it. A read that succeeds renews it at the moment the read started.
func TestAProbeSuccessFromAReadErrorDoesNotRefreshMetricEvidence(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	const consumer = "listener-binding-read-error"
	held := newHeldInfoClient(t, consumer)
	rig.holder.acquire().bound(held.client.SubSubject())
	rig.relay.relays.setOwned(true)

	// A positive read 30 s after the bind renews the evidence at its start.
	rig.clock.Advance(30 * time.Second)
	if err := durableProbe(testwait.Context(t), held.client, consumer, rig.holder); err != nil {
		t.Fatalf("the probe of the bound durable answered %v, want nil", err)
	}
	// A read whose answer the relay holds fails at its context's end, 75 s after the bind.
	held.hold()
	rig.clock.Advance(45 * time.Second)
	readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := durableProbe(readCtx, held.client, consumer, rig.holder); err != nil {
		t.Fatalf("the probe whose read failed answered %v, want nil: an unclassified error is no probe failure", err)
	}
	if !held.relay.Held() {
		t.Fatal("the failed read's answer is not at the relay: the read did not reach the server through it")
	}
	// The renewal at 30 s is 89 s old at 119 s, and 90 s old at 120 s.
	rig.clock.Advance(44 * time.Second)
	rig.requireContribution(t, "89 s after the last positive read", bindingLive, 3)
	rig.clock.Advance(time.Second)
	rig.requireNone(t, "90 s after the last positive read, 45 s after a failed read the probe answered nil")
	if !rig.relay.relays.holdsBinding() {
		t.Fatal("the failed read or the expiry changed the relays' ownership")
	}
}

// A health pass that stops at a cache's failure runs no durable probe, and so renews no evidence:
// the stamp expires 90 s after the bind.
func TestBindingMetricEvidenceExpiresWhenTheProbeIsSkipped(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	const consumer = "listener-binding-skipped-probe"
	client := setupTestNATS(t)
	bindBoundDurable(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	rig.holder.acquire().bound(client.SubSubject())
	rig.relay.relays.setOwned(true)
	// A cache whose connection is closed fails its ping.
	closed := setupTestNATS(t)
	registry, err := store.Open(t.Context(), closed.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the registry the closed connection fails: %v", err)
	}
	closed.Close()
	var probes atomic.Int64
	probe := func() error {
		probes.Add(1)
		return durableProbe(testwait.Context(t), client, consumer, rig.holder)
	}
	rig.clock.Advance(30 * time.Second)
	if err := checkSelfHealth([]listenerCache{{name: "interest", cache: registry}}, nil, probe); err == nil {
		t.Fatal("the health pass over a cache whose connection is closed passed")
	}
	if n := probes.Load(); n != 0 {
		t.Fatalf("the health pass that stopped at the cache ran %d durable probes, want none", n)
	}
	rig.clock.Advance(metricEvidenceTestBound - 30*time.Second - time.Millisecond)
	rig.requireContribution(t, "a millisecond short of 90 s after the bind", bindingLive, 3)
	rig.clock.Advance(time.Millisecond)
	rig.requireNone(t, "90 s after the bind, its only probe skipped")
}

// A read of the durable that started under one binding generation and answers after a rebind
// published new evidence renews nothing: the new evidence's stamp stands, neither moved back to
// the old read's start nor forward to its answer.
func TestOldBindingReadsCannotRefreshTheNewBindingEvidence(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	const consumer = "listener-binding-old-read"
	held := newHeldInfoClient(t, consumer)
	rig.holder.acquire().bound(held.client.SubSubject())
	rig.relay.relays.setOwned(true)
	reads := collectBindingReads(rig.holder)
	held.hold()

	// The old generation's read starts 10 s after its bind, and its answer stays at the relay.
	rig.clock.Advance(10 * time.Second)
	returned := make(chan error, 1)
	go func() { returned <- durableProbe(context.Background(), held.client, consumer, rig.holder) }()
	waitBindingFact(t, "the old generation's read to reach the relay", func() (string, bool) {
		return "no answer held", held.relay.Held()
	})
	// A rebind publishes new evidence 20 s after the first bind, under a new subscription.
	rig.clock.Advance(10 * time.Second)
	rig.holder.acquire().bound("binding-rebound-subject")
	// The old read's positive answer arrives 30 s after the first bind.
	rig.clock.Advance(10 * time.Second)
	if err := held.relay.Release(); err != nil {
		t.Fatalf("release the old read's answer: %v", err)
	}
	if err := testwait.Receive(t, "the old generation's probe to return", returned); err != nil {
		t.Fatalf("the old generation's probe answered %v, want nil", err)
	}
	requireStaleBindingRead(t, reads, "an old binding generation")
	// The new evidence, stamped at 20 s, is 85 s old at 105 s and 90 s old at 110 s.
	rig.clock.Advance(75 * time.Second)
	rig.requireContribution(t, "85 s after the rebind's evidence", bindingLive, 3)
	rig.clock.Advance(5 * time.Second)
	rig.requireNone(t, "90 s after the rebind's evidence, the old read's answer 80 s old")
}

// The real self-health monitor, ticking on the rig's controlled clock every 30 s, keeps a bound
// durable's evidence fresh through more than two intervals: every collection between its probes
// serves the contribution, long past 90 s after the bind.
func TestHealthyBindingConfirmationsKeepMetricContributionsFresh(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	const consumer = "listener-binding-healthy"
	client := setupTestNATS(t)
	bindBoundDurable(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	rig.holder.acquire().bound(client.SubSubject())
	rig.relay.relays.setOwned(true)
	ctx, cancel := context.WithCancel(context.Background())
	var probes atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(ctx, rig.clock, logging.New("test"),
			func() error {
				return checkSelfHealth(nil, nil, func() error {
					defer probes.Add(1)
					return durableProbe(ctx, client, consumer, rig.holder)
				})
			},
			nil, client.Connected, nil, nil, 30*time.Second, 3)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the self-health monitor to stop", done)
	})
	const ticks = 4
	for tick := 1; tick <= ticks; tick++ {
		armed := testwait.Until(t, fmt.Sprintf("the monitor to arm tick %d", tick), func() (time.Time, bool) {
			armed := rig.clock.Armed()
			if len(armed) == 0 {
				return time.Time{}, false
			}
			return armed[0], true
		})
		rig.clock.Set(armed)
		// The next tick is armed only once this tick's probe has returned (clock.Ticker).
		testwait.Until(t, fmt.Sprintf("tick %d's probe to return", tick), func() (string, bool) {
			next := rig.clock.Armed()
			return fmt.Sprintf("%d probes, armed %v", probes.Load(), next), probes.Load() >= int64(tick) && len(next) > 0 && next[0].After(armed)
		})
		rig.requireContribution(t, fmt.Sprintf("after tick %d, %s after the bind", tick, rig.clock.Now().Sub(bindingClockStart)), bindingLive, 3)
	}
	if elapsed := rig.clock.Now().Sub(bindingClockStart); elapsed <= metricEvidenceTestBound {
		t.Fatalf("the monitor ran %s past the bind, want more than %s", elapsed, metricEvidenceTestBound)
	}
}

// envoy_live_sessions and envoy_roles_held report the sessions of this listener's machine and the
// roles they hold, and no other machine's; no sample while the process does not hold the binding;
// the binding lost through setOwned(false) removes them, and a genuine rebind, whose evidence the
// holder publishes before setOwned(true), brings them back; and none once the stop begins.
func TestLiveSessionsAndRolesHeldAreReportedByTheListenerOfTheirMachine(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	rig.requireNone(t, "the binding not held")
	rig.holder.acquire().bound("binding-own-subject")
	rig.relay.relays.setOwned(true)
	rig.requireContribution(t, "the binding held with fresh evidence", bindingLive, 3)
	rig.relay.relays.setOwned(false)
	rig.requireNone(t, "the binding lost")
	rig.clock.Advance(10 * time.Second)
	rig.holder.acquire().bound("binding-rebound-subject")
	rig.relay.relays.setOwned(true)
	rig.requireContribution(t, "the binding taken again with new evidence", bindingLive, 3)
	stopping, stop := context.WithCancel(context.Background())
	rig.contributions.stopping.Store(&stopping)
	stop()
	rig.requireNone(t, "once the stop begins")
}

// A read of the old subscription is ignored even without a new holder generation. Replacing the
// native subscription changes Client.SubSubject while the old read's positive response is held.
func TestOldSubscriptionReadsCannotRefreshMetricEvidence(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	const consumer = "listener-binding-old-subscription"
	held := newHeldInfoClient(t, consumer)
	oldSubject := held.client.SubSubject()
	rig.holder.acquire().bound(oldSubject)
	rig.relay.relays.setOwned(true)
	rig.requireContribution(t, "the original binding", bindingLive, 3)
	reads := collectBindingReads(rig.holder)
	held.hold()
	rig.clock.Advance(10 * time.Second)
	returned := make(chan error, 1)
	go func() { returned <- durableProbe(testwait.Context(t), held.client, consumer, rig.holder) }()
	waitBindingFact(t, "the old subscription read to reach the relay", func() (string, bool) { return "no held answer", held.relay.Held() })
	rig.clock.Advance(10 * time.Second)
	bindBoundDurable(t, held.client, "listener-binding-replacement-subscription", func(msg *natsgo.Msg) { _ = msg.Ack() })
	if current := held.client.SubSubject(); current == "" || current == oldSubject {
		t.Fatalf("replacing the native subscription left subject %q, want a new subscription instead of %q", current, oldSubject)
	}
	if err := held.relay.Release(); err != nil {
		t.Fatal(err)
	}
	// The unchanged health check confirms the old durable is unbound from the replacement
	// subscription. Let its second native read through as well.
	held.stop = gaugeHeldPump(t, held.relay)
	if err := testwait.Receive(t, "the old subscription's probe to return", returned); !errors.Is(err, errDurableUnbound) {
		t.Fatalf("old subscription health result = %v, want the unchanged confirmed-unbound result", err)
	}
	requireStaleBindingRead(t, reads, "an old subscription")
	rig.clock.Advance(75 * time.Second)
	rig.requireNone(t, "95s after the bind; the old subscription's read must not extend its stamp to 10s")
}

// A delayed positive read of the current generation refreshes at its read-start time, not at its
// completion: a read begun at 45s and completed at 89s expires at 135s.
func TestBindingMetricReadFreshnessUsesReadStartNotCompletion(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	const consumer = "listener-binding-delayed-current"
	held := newHeldInfoClient(t, consumer)
	rig.holder.acquire().bound(held.client.SubSubject())
	rig.relay.relays.setOwned(true)
	rig.requireContribution(t, "the original binding", bindingLive, 3)
	held.hold()
	rig.clock.Advance(45 * time.Second)
	returned := make(chan error, 1)
	go func() { returned <- durableProbe(testwait.Context(t), held.client, consumer, rig.holder) }()
	waitBindingFact(t, "the current read to reach the relay", func() (string, bool) { return "no held answer", held.relay.Held() })
	rig.clock.Advance(44 * time.Second)
	if err := held.relay.Release(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the delayed current probe to return", returned); err != nil {
		t.Fatal(err)
	}
	rig.clock.Advance(45 * time.Second)
	rig.requireContribution(t, "134s: the current read started 89s ago", bindingLive, 3)
	rig.clock.Advance(time.Second)
	rig.requireNone(t, "135s: the read-start stamp is 90s old, its completion only 46s old")
}

// Ending the confirmation wait after the first proved unbound read preserves durableProbe's nil
// health return but supplies no positive metric evidence.
func TestAnInterruptedBindingConfirmationDoesNotRefreshMetricEvidence(t *testing.T) {
	t.Parallel()
	rig := newBindingRig(t)
	rig.seed(t, bindingSessions(rig.relay.relays.machineID))
	const consumer = "listener-binding-interrupted"
	client := setupTestNATS(t)
	bindBoundDurable(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	rig.holder.acquire().bound(client.SubSubject())
	rig.relay.relays.setOwned(true)
	rig.requireContribution(t, "the original binding", bindingLive, 3)
	recreateListenerDurable(t, client, consumer)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var reads atomic.Int64
	rig.holder.mu.Lock()
	rig.holder.metric.onSettled = func(report observedBindingEvidence) {
		if report.Result != "unbound" || report.Error != "" {
			t.Errorf("raw read = %+v, want an answered unbound read", report)
		}
		reads.Add(1)
		cancel()
	}
	rig.holder.mu.Unlock()
	rig.clock.Advance(45 * time.Second)
	if err := durableProbe(ctx, client, consumer, rig.holder); err != nil {
		t.Fatalf("an interrupted confirming wait returned %v, want the unchanged nil health result", err)
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("the probe settled %d reads, want one before the interrupted confirming wait", n)
	}
	rig.clock.Advance(45 * time.Second)
	rig.requireNone(t, "90s after the bind, the confirmation interrupted at 45s")
}

// A probe reads at most twice. This observer cannot block and reports raw completion even when
// the response is stale; collection assertions alone cannot distinguish a rejected old read from
// an accepted old read whose timestamp happens to precede the newer bind's timestamp.
func collectBindingReads(holder *bindEvidenceHolder) <-chan observedBindingEvidence {
	reads := make(chan observedBindingEvidence, 2)
	holder.mu.Lock()
	holder.metric.onSettled = func(report observedBindingEvidence) { reads <- report }
	holder.mu.Unlock()
	return reads
}

func requireStaleBindingRead(t *testing.T, reads <-chan observedBindingEvidence, what string) {
	t.Helper()
	select {
	case report := <-reads:
		if report.Result != "stale" || report.Error != "" {
			t.Fatalf("%s: raw evidence result = %+v, want stale, never accepted as current positive evidence", what, report)
		}
	default:
		t.Fatalf("%s: the completed native probe reported no raw evidence", what)
	}
}
