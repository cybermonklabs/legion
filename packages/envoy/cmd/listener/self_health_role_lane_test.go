package main

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roleLaneProbePeriod = 10 * time.Millisecond

const roleLaneHealthMachine = "role-lane-health"

const roleLaneInactiveText = "role lane subscription inactive"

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
	terminated       atomic.Bool
	get              func() (int, map[string]any)
	stop             func()
	gate             sync.Mutex

	laneFailures atomic.Int64
}

func newRoleLaneHealthRig(t *testing.T, consumer string) *roleLaneHealthRig {
	t.Helper()
	rig := &roleLaneHealthRig{received: make(chan string, 16), logs: &lockedBuffer{}, busLogs: &lockedBuffer{}}
	rig.seed, rig.public = testnats.User(t)
	rig.granted = testnats.SubscribeGrantConfig(rig.public, "_INBOX.>", contracts.RoleTopicPrefix+">")
	rig.revoked = testnats.SubscribeGrantConfig(rig.public, "_INBOX.>")
	rig.server, rig.uri = testnats.StartConfig(t, rig.granted, []string{"-DV", "-js"}, false)
	seed := rig.seed
	lane, _, err := bus.ConnectRoleLane([]string{rig.uri}, roleLaneHealthMachine, func(msg *natsgo.Msg) { rig.received <- msg.Subject },
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithLogger(slog.New(slog.NewJSONHandler(rig.busLogs, nil))), bus.WithPromptReconnect())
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

	probe := func() error { return checkSelfHealth(deps.caches, lane, nil) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(ctx, clock.Real(), logging.NewWithWriter("test", rig.logs),
			func() error {
				rig.gate.Lock()
				defer rig.gate.Unlock()
				err := probe()
				rig.probes.Add(1)
				if errors.Is(err, errRoleLaneInactive) {
					rig.laneFailures.Add(1)
				}
				return err
			},
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, deps.caches) },
			client.Connected,
			nil,
			func() { rig.terminated.Store(true) },
			roleLaneProbePeriod,
			3,
		)
	}()
	var once sync.Once
	rig.stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(rig.stop)
	return rig
}

func (r *roleLaneHealthRig) reloadBetweenProbes(t *testing.T, config string) {
	t.Helper()
	r.gate.Lock()
	defer r.gate.Unlock()
	if err := r.server.Reload(t, config); err != nil {
		t.Fatalf("reload: %v", err)
	}
}

func (r *roleLaneHealthRig) failures() int {
	n := 0
	for line := range strings.SplitSeq(r.logs.String(), "\n") {
		if strings.Contains(line, `"msg":"self-health probe failed"`) && strings.Contains(line, roleLaneInactiveText) {
			n++
		}
	}
	return n
}

func (r *roleLaneHealthRig) recovered() bool {
	return strings.Contains(r.logs.String(), `"msg":"self-health recovered"`)
}

func (r *roleLaneHealthRig) traceFrom() int { return len(r.server.Log()) }

func (r *roleLaneHealthRig) sent(from int) int {
	return strings.Count(r.server.Log()[from:], "<<- [SUB "+contracts.RoleTopicPrefix+"> ")
}

func (r *roleLaneHealthRig) refusals(from int) int {
	return strings.Count(r.server.Log()[from:], `->> [-ERR Permissions Violation for Subscription to "`+contracts.RoleTopicPrefix+`>"`)
}

func (r *roleLaneHealthRig) sentIn(from int, queue string) int {
	return strings.Count(r.server.Log()[from:], "<<- [SUB "+contracts.RoleTopicPrefix+"> "+queue+" ")
}

func (r *roleLaneHealthRig) restartedFrom(t *testing.T) int {
	t.Helper()
	from := strings.LastIndex(r.server.Log(), "Starting nats-server")
	if from < 0 {
		t.Fatal("the server's log holds no start line; the counts after a restart would read nothing")
	}
	return from
}

func (r *roleLaneHealthRig) queueChanges() []string {
	var lines []string
	for line := range strings.SplitSeq(r.busLogs.String(), "\n") {
		if strings.Contains(line, "sent again in another queue group") {
			lines = append(lines, line)
		}
	}
	return lines
}

func (r *roleLaneHealthRig) revoke(t *testing.T) {
	t.Helper()
	if err := r.server.Reload(t, r.revoked); err != nil {
		t.Fatalf("reload without the role lane's grant: %v", err)
	}
}

func (r *roleLaneHealthRig) requireFailing(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the self-health probe to fail on the role lane twice", func() (int, bool) {
		failures := r.failures()
		return failures, failures >= 2
	})
	testwait.Until(t, "/healthz to answer 503 for the role lane", func() (string, bool) {
		code, body := r.get()
		return fmt.Sprintf("%d %v", code, body), code == http.StatusServiceUnavailable && body["error"] == roleLaneInactiveText
	})
}

func (r *roleLaneHealthRig) requireStopped(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the monitor to log self-health recovered", r.recovered)
	failed, probed := r.failures(), r.probes.Load()
	testwait.Until(t, "five more probes", func() (int64, bool) {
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
	if err := conn.Flush(); err != nil {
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
		testwait.Eventually(t, "the self-health probe to fail on the role lane", func() bool { return rig.failures() >= 1 })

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

		rig.server.Restart(t, rig.granted)
		rig.requireStopped(t)
		rig.requireDelivers(t)
		if reconnects := rig.lane.Conn.Stats().Reconnects; reconnects == 0 {
			t.Fatal("the role lane never reconnected; this row proves nothing about a reconnect")
		}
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
	testwait.Until(t, "the self-health probe to fail on the role lane four times", func() (int, bool) {
		failures := rig.failures()
		return failures, failures >= 4
	})
	rig.stop()
	if err := rig.lane.Conn.Flush(); err != nil {
		t.Fatalf("flush the role lane: %v", err)
	}

	failures, probes, sent, refusals := int(rig.laneFailures.Load()), int(rig.probes.Load()), rig.sent(from), rig.refusals(from)
	if sent != 2*failures || sent > 2*probes {
		t.Fatalf("the role lane sent its subscription %d times over %d probes, %d of them failed on it; want one SUB per queue group per failed probe", sent, probes, failures)
	}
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
	testwait.Until(t, "ten probes", func() (int64, bool) {
		probes := rig.probes.Load()
		return probes, probes >= 10
	})
	rig.stop()
	if err := rig.lane.Conn.Flush(); err != nil {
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
