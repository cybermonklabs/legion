package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// roleLaneHealthPeriod is the self-health period the monitors of these tests run at, main's own
// (30 s, the interval main.go passes runSelfHealthMonitor), the rig's (roleLaneHealthRig.clock) and
// self_health_role_lane_order_test.go's alike. Each monitor runs on a fake clock a row moves to each
// tick the monitor arms (probedUntil), so no row waits on the period or on any other span of time:
// each waits for an event it counts (a probe, a failure line, a SUB in the server's trace), and the
// probe reads the server's own answer to each send (bus.Client.ResendRefusedCore), never the mark
// the client's error callback sets after it.
const roleLaneHealthPeriod = 30 * time.Second

// roleLaneHealthMachine is the rig's machine id, which names the machine's queue group, the second
// group the role lane may subscribe in (bus.ListenerQueue).
const roleLaneHealthMachine = "role-lane-health"

// roleLaneInactiveText is the error /healthz answers, and the self-health probe fails with, while
// the role lane forwards nothing.
const roleLaneInactiveText = "role lane subscription inactive"

// roleLaneHealthRig is a listener's role lane on a NATS server of its own, beside the /healthz of a
// listener whose bus, caches and bound durable are on another server, with the self-health monitor
// running over both at roleLaneHealthPeriod on clock, a fake nothing but a row's wait moves
// (probedUntil). The lane server's one user may subscribe to the role lane's subject, in either
// queue group, under granted, and not under revoked, and the test changes that grant by a reload or
// a restart. The server traces every protocol line, so the test counts the subscriptions the lane
// sends and the server's refusals of them. busLogs holds what the lane's client logs, through a
// logger of the rig's own (bus.WithLogger), the lane's line for a change of queue group among it,
// so the rig reads its own lane's lines alone and runs beside other tests. The lane redials at once
// after a cut (bus.WithPromptReconnect), where nats.go's own wait is a second; no row reads how
// soon it redials. Each probe runs under gate, so a test that holds it orders a change of the grant
// against the probes (reloadBetweenProbes).
type roleLaneHealthRig struct {
	server           *testnats.Server
	uri, seed        string
	public           string
	granted, revoked string
	lane             *bus.Client
	client           *bus.Client
	caches           []listenerCache
	received         chan string
	logs             *lockedBuffer
	busLogs          *lockedBuffer
	probes           atomic.Int64
	clock            *clocktest.Fake
	terminated       atomic.Bool
	get              func() (int, map[string]any)
	stop             func()
	gate             sync.Mutex
}

func newRoleLaneHealthRig(t *testing.T, consumer string) *roleLaneHealthRig {
	t.Helper()
	rig := &roleLaneHealthRig{received: make(chan string, 16), logs: &lockedBuffer{}, busLogs: &lockedBuffer{}, clock: clocktest.New(time.Now())}
	rig.seed, rig.public = testnats.User(t)
	rig.granted = testnats.SubscribeGrantConfig(rig.public, "_INBOX.>", contracts.RoleTopicPrefix+">")
	rig.revoked = testnats.SubscribeGrantConfig(rig.public, "_INBOX.>")
	rig.server, rig.uri = testnats.StartConfig(t, rig.granted, []string{"-DV", "-js"}, false)
	seed := rig.seed
	lane, _, err := bus.ConnectRoleLane([]string{rig.uri}, roleLaneHealthMachine, func(msg *natsgo.Msg) { rig.received <- msg.Subject },
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithLogger(slog.New(slog.NewJSONHandler(rig.busLogs, nil))), bus.WithPromptReconnect(),
		bus.WithWindowClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("open the role lane: %v", err)
	}
	t.Cleanup(lane.Close)
	rig.lane = lane

	client := setupTestNATS(t)
	deps := openHealthzDeps(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	deps.roleLane = lane
	rig.client, rig.caches = client, deps.caches
	rig.get = serveHealthz(deps)
	if code, body := rig.get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("before any grant changes: /healthz = %d %v, want 200 healthy", code, body)
	}

	// The probe main runs: checkSelfHealth over the caches, the role lane and the durable probe,
	// here with no durable probe, since the durable stays bound throughout.
	probe := func() error { return checkSelfHealth(deps.caches, lane, nil) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(ctx, rig.clock, logging.NewWithWriter("test", rig.logs),
			func() error {
				rig.gate.Lock()
				defer rig.gate.Unlock()
				err := probe()
				rig.probes.Add(1)
				return err
			},
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, deps.caches) },
			client.Connected,
			nil,
			func() { rig.terminated.Store(true) },
			roleLaneHealthPeriod,
			3,
		)
	}()
	var once sync.Once
	rig.stop = func() {
		once.Do(func() {
			cancel()
			testwait.Receive(t, "the self-health monitor to return after its cancel", done)
		})
	}
	t.Cleanup(rig.stop)
	return rig
}

// probedUntil waits until read holds and returns what it read then, moving monitor, the fake clock
// a self-health monitor ticks on and nothing else arms, to each tick the monitor arms meanwhile,
// as tickSelfHealthMonitor does: the monitor arms its next tick only once the probe of the tick
// before, the rebuild and probe it may have led to, and the lines it logs, are done
// (clock.Ticker), so each move makes one tick's work. It reads what is armed before it asks read:
// a tick armed then means the monitor is waiting, with every probe so far done, so it moves the
// clock only past a reading of all of them, and makes no probe once read holds. A monitor that has
// returned arms nothing, so a read that does not hold by then fails at the shared give-up, naming
// what and the last reading.
func probedUntil[T any](t *testing.T, monitor *clocktest.Fake, what string, read func() (T, bool)) T {
	t.Helper()
	return testwait.Until(t, what, func() (T, bool) {
		armed := monitor.Armed()
		got, holds := read()
		if !holds && len(armed) > 0 {
			monitor.Set(armed[0])
		}
		return got, holds
	})
}

// reloadBetweenProbes reloads the server with config while no probe runs. A probe that sent the
// lane's subscription during the reload could have its shared queue group's send refused under the
// old grant and its machine group's send accepted under the new one, and the lane would then keep
// the machine's group: the test orders the reload against the probes so it reads the reload's own
// outcome, which in production is one round trip in each 30 s probe.
func (r *roleLaneHealthRig) reloadBetweenProbes(t *testing.T, config string) {
	t.Helper()
	r.gate.Lock()
	defer r.gate.Unlock()
	if err := r.server.Reload(t, config); err != nil {
		t.Fatalf("reload: %v", err)
	}
}

// failures counts the monitor's `self-health probe failed` lines that name the role lane.
func (r *roleLaneHealthRig) failures() int {
	n := 0
	for line := range strings.SplitSeq(r.logs.String(), "\n") {
		if strings.Contains(line, `"msg":"self-health probe failed"`) && strings.Contains(line, roleLaneInactiveText) {
			n++
		}
	}
	return n
}

// recovered reports whether the monitor logged `self-health recovered`.
func (r *roleLaneHealthRig) recovered() bool {
	return strings.Contains(r.logs.String(), `"msg":"self-health recovered"`)
}

// traceFrom is where the server's log ends now, for sent and refusals to count from.
func (r *roleLaneHealthRig) traceFrom() int { return len(r.server.Log()) }

// sent counts the subscriptions to the role lane's subject the server received after from.
func (r *roleLaneHealthRig) sent(from int) int {
	return strings.Count(r.server.Log()[from:], "<<- [SUB "+contracts.RoleTopicPrefix+"> ")
}

// refusals counts the server's refusals of a subscription to the role lane's subject after from:
// its revocation of one it held, and its refusal of each one it was sent while it holds no grant.
func (r *roleLaneHealthRig) refusals(from int) int {
	return strings.Count(r.server.Log()[from:], `->> [-ERR Permissions Violation for Subscription to "`+contracts.RoleTopicPrefix+`>"`)
}

// sentIn counts the subscriptions to the role lane's subject in queue group queue that the server
// received after from. The server traces each as `<<- [SUB <subject> <queue> <sid>]`.
func (r *roleLaneHealthRig) sentIn(from int, queue string) int {
	return strings.Count(r.server.Log()[from:], "<<- [SUB "+contracts.RoleTopicPrefix+"> "+queue+" ")
}

// restartedFrom is where the trace of the server's last start begins, so every line after it is the
// running server's: a restart keeps one log, and nats-server opens each start with this line.
func (r *roleLaneHealthRig) restartedFrom(t *testing.T) int {
	t.Helper()
	from := strings.LastIndex(r.server.Log(), "Starting nats-server")
	if from < 0 {
		t.Fatal("the server's log holds no start line; the counts after a restart would read nothing")
	}
	return from
}

// queueChanges lists the lane's log lines for a change of queue group
// (bus.Client.ResendRefusedCore's WARN), each as the JSON record the bus wrote.
func (r *roleLaneHealthRig) queueChanges() []string {
	var lines []string
	for line := range strings.SplitSeq(r.busLogs.String(), "\n") {
		if strings.Contains(line, "sent again in another queue group") {
			lines = append(lines, line)
		}
	}
	return lines
}

// revoke reloads the server without the user's grant on the role lane's subject: the server keeps
// the lane's connection and revokes its subscription.
func (r *roleLaneHealthRig) revoke(t *testing.T) {
	t.Helper()
	if err := r.server.Reload(t, r.revoked); err != nil {
		t.Fatalf("reload without the role lane's grant: %v", err)
	}
}

// requireFailing waits until the probe has failed on the role lane at least twice, so across at
// least two periods, moving the monitor's clock to each tick meanwhile (probedUntil), and /healthz
// answers 503 for it.
func (r *roleLaneHealthRig) requireFailing(t *testing.T) {
	t.Helper()
	probedUntil(t, r.clock, "the self-health probe to fail on the role lane twice", func() (int, bool) {
		failures := r.failures()
		return failures, failures >= 2
	})
	testwait.Until(t, "/healthz to answer 503 for the role lane", func() (string, bool) {
		code, body := r.get()
		return fmt.Sprintf("%d %v", code, body), code == http.StatusServiceUnavailable && body["error"] == roleLaneInactiveText
	})
}

// requireStopped waits for the monitor's `self-health recovered`, then for five more probes, moving
// the monitor's clock to each tick meanwhile (probedUntil), and fails when any of them failed on
// the role lane or /healthz does not answer 200 healthy.
func (r *roleLaneHealthRig) requireStopped(t *testing.T) {
	t.Helper()
	probedUntil(t, r.clock, "the monitor to log self-health recovered", func() (bool, bool) {
		recovered := r.recovered()
		return recovered, recovered
	})
	failed, probed := r.failures(), r.probes.Load()
	probedUntil(t, r.clock, "five more probes", func() (int64, bool) {
		probes := r.probes.Load()
		return probes - probed, probes >= probed+5
	})
	if after := r.failures(); after != failed {
		t.Fatalf("the probe failed on the role lane %d more times after it recovered; the monitor logged:\n%s", after-failed, r.logs.String())
	}
	if code, body := r.get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("once the role lane is back: /healthz = %d %v, want 200 healthy", code, body)
	}
}

// requireDelivers publishes a role message as the lane's user and waits for the lane to receive
// it, so a lane read as healthy is one the server delivers to.
func (r *roleLaneHealthRig) requireDelivers(t *testing.T) {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, r.uri, r.seed)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	defer conn.Close()
	topic := contracts.RoleTopicPrefix + "health-probe"
	if err := conn.Publish(topic, []byte("{}")); err != nil {
		t.Fatalf("publish %s: %v", topic, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush %s: %v", topic, err)
	}
	if got := testwait.Receive(t, "the role lane to receive "+topic, r.received); got != topic {
		t.Fatalf("the role lane received %s, want %s", got, topic)
	}
}

// When the hub takes the role lane's grant away, the server reports the refusal once and nothing
// retried it. /healthz then answered 503 for as long as the refusal lasted, but the self-health
// probe did not read the role lane, so `self-health probe failed`, the line the deployment's alert
// matches, was never logged. The probe now fails on the lane every period while it is refused, and
// stops once the lane is back. The hub changes a grant by a reload, which keeps the connection, so
// the probe sends the refused subscription again each period: a reload that gives the grant back
// brings the lane back with no reconnect, in the shared queue group it held, and so does one that
// takes away only the shared queue group's grant, which leaves the lane in its machine's group, as a
// start would. A reconnect, which sends every subscription again, brings it back too, in the shared
// group: while no group accepted it, the lane kept the subscription it held, so a refused attempt in
// the machine's group is not the one the reconnect sends, which would keep the lane in that group
// and have each listener's lane forward every role message.
func TestTheSelfHealthProbeFailsWhileTheRoleLaneIsRefusedAndStopsOnceItIsBack(t *testing.T) {
	t.Parallel()
	t.Run("a reload gives the grant back", func(t *testing.T) {
		t.Parallel()
		rig := newRoleLaneHealthRig(t, "role-lane-health-reload")
		rig.revoke(t)
		rig.requireFailing(t)

		rig.reloadBetweenProbes(t, rig.granted)
		rig.requireStopped(t)
		rig.requireDelivers(t)
		if reconnects := rig.lane.Conn.Stats().Reconnects; reconnects != 0 {
			t.Fatalf("the role lane reconnected %d times; this way out must need no reconnect", reconnects)
		}
		if changes := rig.queueChanges(); len(changes) != 0 {
			t.Fatalf("the role lane logged a change of queue group, though it came back in the shared group it held:\n%s", strings.Join(changes, "\n"))
		}
		if rig.terminated.Load() {
			t.Fatal("the monitor terminated the listener over the role lane")
		}
	})

	t.Run("a reload takes away only the shared group's grant", func(t *testing.T) {
		t.Parallel()
		rig := newRoleLaneHealthRig(t, "role-lane-health-shared")
		machineQueue := bus.ListenerQueue(roleLaneHealthMachine)
		rig.revoked = testnats.SubscribeGrantConfig(rig.public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+machineQueue)
		from := rig.traceFrom()
		rig.revoke(t)
		probedUntil(t, rig.clock, "the self-health probe to fail on the role lane", func() (int, bool) {
			failures := rig.failures()
			return failures, failures >= 1
		})

		rig.requireStopped(t)
		rig.requireDelivers(t)
		if accepted := strings.Count(rig.server.Log()[from:], "<<- [SUB "+contracts.RoleTopicPrefix+"> "+machineQueue+" "); accepted != 1 {
			t.Fatalf("the role lane sent its subscription in the machine's queue group %s %d times, want once", machineQueue, accepted)
		}
		if reconnects := rig.lane.Conn.Stats().Reconnects; reconnects != 0 {
			t.Fatalf("the role lane reconnected %d times; this way out must need no reconnect", reconnects)
		}
		changes := rig.queueChanges()
		if len(changes) != 1 || !strings.Contains(changes[0], `"queue":"`+machineQueue+`"`) || !strings.Contains(changes[0], `"refused_queue":"`+bus.RoleLaneQueue+`"`) {
			t.Fatalf("the role lane logged %d changes of queue group; want one, from %s to %s:\n%s", len(changes), bus.RoleLaneQueue, machineQueue, strings.Join(changes, "\n"))
		}
		if rig.terminated.Load() {
			t.Fatal("the monitor terminated the listener over the role lane")
		}
	})

	t.Run("a reconnect", func(t *testing.T) {
		t.Parallel()
		rig := newRoleLaneHealthRig(t, "role-lane-health-reconnect")
		rig.revoke(t)
		rig.requireFailing(t)

		// A restart onto the grant drops every connection: the lane reconnects, at once
		// (bus.WithPromptReconnect), and nats.go sends its subscription again.
		rig.server.Restart(t, rig.granted)
		rig.requireStopped(t)
		rig.requireDelivers(t)
		if reconnects := rig.lane.Conn.Stats().Reconnects; reconnects == 0 {
			t.Fatal("the role lane never reconnected; this row proves nothing about a reconnect")
		}
		// What the restarted server received is the subscription the lane held: the shared group's,
		// once, and none in the machine's group.
		from := rig.restartedFrom(t)
		machineQueue := bus.ListenerQueue(roleLaneHealthMachine)
		if shared, machine := rig.sentIn(from, bus.RoleLaneQueue), rig.sentIn(from, machineQueue); shared != 1 || machine != 0 {
			t.Fatalf("the restarted server received the role lane's subscription %d times in the shared group %s and %d times in the machine's group %s; want once in the shared group and never in the machine's", shared, bus.RoleLaneQueue, machine, machineQueue)
		}
		if changes := rig.queueChanges(); len(changes) != 0 {
			t.Fatalf("the role lane logged a change of queue group, though it came back in the shared group it held:\n%s", strings.Join(changes, "\n"))
		}
		if rig.terminated.Load() {
			t.Fatal("the monitor terminated the listener over the role lane")
		}
	})
}

// While the grant stays missing, each failed probe sends the refused subscription once in each of
// the lane's two queue groups, the shared one and the machine's, and no more: the server refuses
// each SUB, and nothing else sends one.
func TestTheSelfHealthProbeSendsARefusedRoleLaneAgainOncePerPeriod(t *testing.T) {
	t.Parallel()
	rig := newRoleLaneHealthRig(t, "role-lane-health-missing")
	from := rig.traceFrom()
	rig.revoke(t)
	rig.requireFailing(t)
	probedUntil(t, rig.clock, "the self-health probe to fail on the role lane four times", func() (int, bool) {
		failures := rig.failures()
		return failures, failures >= 4
	})
	rig.stop()
	// The flush returns once the server has handled every protocol line the lane sent before it,
	// so the trace holds every SUB the probes sent.
	if err := rig.lane.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the role lane: %v", err)
	}

	failures, probes, sent, refusals := rig.failures(), int(rig.probes.Load()), rig.sent(from), rig.refusals(from)
	if sent != 2*failures || sent > 2*probes {
		t.Fatalf("the role lane sent its subscription %d times over %d probes, %d of them failed on it; want one SUB per queue group per failed probe", sent, probes, failures)
	}
	// One refusal is the reload's revocation, and each other one answers a SUB.
	if refusals != sent+1 {
		t.Fatalf("the server refused the role lane's subscription %d times for %d SUBs; want the revocation and one refusal per SUB", refusals, sent)
	}
	if code, body := rig.get(); code != http.StatusServiceUnavailable || body["error"] != roleLaneInactiveText {
		t.Fatalf("with the grant still missing: /healthz = %d %v, want 503 %q", code, body, roleLaneInactiveText)
	}
	if rig.recovered() {
		t.Fatalf("the monitor logged self-health recovered while the grant was missing:\n%s", rig.logs.String())
	}
	if rig.terminated.Load() {
		t.Fatal("the monitor terminated the listener over the role lane")
	}
}

// A role lane that stays granted fails no probe, and the probe sends it no subscription.
func TestTheSelfHealthProbeLogsNothingForAHealthyRoleLane(t *testing.T) {
	t.Parallel()
	rig := newRoleLaneHealthRig(t, "role-lane-health-control")
	from := rig.traceFrom()
	probedUntil(t, rig.clock, "ten probes", func() (int64, bool) {
		probes := rig.probes.Load()
		return probes, probes >= 10
	})
	rig.stop()
	if err := rig.lane.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the role lane: %v", err)
	}
	if strings.Contains(rig.logs.String(), "self-health probe failed") {
		t.Fatalf("a healthy role lane failed the probe; the monitor logged:\n%s", rig.logs.String())
	}
	if sent := rig.sent(from); sent != 0 {
		t.Fatalf("the probe sent a healthy role lane's subscription %d times, want 0", sent)
	}
	if code, body := rig.get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("with the role lane healthy: /healthz = %d %v, want 200 healthy", code, body)
	}
	rig.requireDelivers(t)
}
