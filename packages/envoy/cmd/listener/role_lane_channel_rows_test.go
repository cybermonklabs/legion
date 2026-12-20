package main

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func copiedLaneValuesReportOnce(t *testing.T) {
	const prefix = "copied_lane_values_report_once"
	harness := newListenerDeliveryHarness(t)
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	var once sync.Once
	forwards := newRoleForwarderLimited(harness.config, 1)
	cleanupRoleForwarder(t, forwards)
	lane := laneOnHarness(t, harness, func(*nats.Msg) { once.Do(func() { close(entered) }); <-release }, forwards)
	t.Cleanup(let)
	publisher := testnats.Connect(t, harness.client.Connection().ConnectedUrl())
	t.Cleanup(publisher.Close)
	for range 5 {
		publishRoleMessage(t, publisher, "copied-lane-report", prefix)
	}
	if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := lane.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, prefix+": first handler owns its message", entered)
	copyOfLane := lane
	ended := make(chan struct{}, 2)
	for _, value := range []roleLane{lane, copyOfLane} {
		go func(l roleLane) { l.drain(harness.config.logger, time.Second); ended <- struct{}{} }(value)
	}
	waitFor(t, prefix+": shared drain count to be reported", func() bool { return len(linesIn(harness.logs.String(), roleLaneUndrainedLine, nil)) > 0 })
	let()
	for range 2 {
		testwait.Receive(t, prefix+": copied caller completion", ended)
	}
	if lines := linesIn(harness.logs.String(), roleLaneUndrainedLine, nil); len(lines) != 1 || lines[0]["pending"] != float64(4) {
		t.Fatalf("%s: aggregate ERROR lines=%v, want one count of four", prefix, lines)
	}
	if n := counterValue(t, metricsBody(t, harness), deliveredSeries(roleStopUntakenStatus)); n != 4 {
		t.Fatalf("%s: aggregate metric=%d, want one addition of four", prefix, n)
	}
}

func decodeReturnsBalanceEntryAndLeave(t *testing.T) {
	const prefix = "decode_returns_balance_entry_and_leave"
	harness := newListenerDeliveryHarness(t)
	cfg := wireTestRoleForwarder(t, harness.config)
	inner := coreNATSDeliveryHandler(cfg)
	returned := make(chan struct{}, 2)
	lane := laneOnHarness(t, harness, func(msg *nats.Msg) { inner(msg); returned <- struct{}{} }, cfg.roleForwards)
	publisher := testnats.Connect(t, harness.client.Connection().ConnectedUrl())
	t.Cleanup(publisher.Close)
	item := listenerTestEnvelope("notifications.team.no-recipient", prefix)
	for _, data := range [][]byte{[]byte("not JSON"), marshalListenerEnvelope(t, item)} {
		if err := publisher.Publish(contracts.RoleTopicPrefix+"outer-decode", data); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		testwait.Receive(t, prefix+": complete outer callback including early decode/non-role return", returned)
	}
	if !cfg.roleForwards.pending.wait(testwait.Context(t)) {
		t.Fatal(prefix + ": outer callback leaked pending ownership")
	}
	lane.drain(cfg.logger, time.Second)
	d := lane.client.BeginRoleLaneDrain(time.Second)
	if n, measured := d.Untaken(); !measured || n != 0 {
		t.Fatalf("%s: completed early-return callbacks entered U=%d measured=%t", prefix, n, measured)
	}
}

func postCutSlowConsumerGaugeStaysFixed(t *testing.T) {
	const prefix = "post_cut_slow_consumer_gauge_stays_fixed"
	harness := newListenerDeliveryHarness(t)
	hold := testnats.StartHandshakeHold(t, harness.client.Connection().ConnectedUrl())
	met := metrics.New()
	start := newNATSStart(time.Minute)
	at := time.Now()
	clk := clocktest.New(at)
	start.extra = []bus.ConnectOption{bus.WithClock(clk), bus.WithLogger(harness.config.logger.Slog())}
	f := newRoleForwarderLimited(harness.config, 1)
	cleanupRoleForwarder(t, f)
	lane, err := startRoleLane(config.Service{NATSURLs: []string{hold.URL()}, MachineID: "post-cut-gauge"}, nil, func(*nats.Msg) {}, f, met, harness.config.logger, start)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lane.client.Close)
	// Registered again so LIFO cleanup joins the forwarder before lane.client.Close; the helper is idempotent.
	cleanupRoleForwarder(t, f)
	if lane.stopWatch != nil {
		t.Cleanup(lane.stopWatch)
	}
	conn := lane.client.Connection()
	callback := conn.Opts.AsyncErrorCB
	completed := make(chan struct{}, 8)
	releaseCallback := make(chan struct{})
	letCallback := sync.OnceFunc(func() { close(releaseCallback) })
	t.Cleanup(letCallback)
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		callback(nc, sub, err)
		if errors.Is(err, nats.ErrSlowConsumer) {
			completed <- struct{}{}
			<-releaseCallback
		}
	})
	let := hold.HoldWriteLockUnfrozen(t, conn)
	t.Cleanup(let)
	d := lane.client.BeginRoleLaneDrain(time.Second)
	clk.AwaitArmedAt(t, prefix+": share timer before native cleanup", at.Add(700*time.Millisecond))
	clk.Set(at.Add(700 * time.Millisecond))
	testwait.Receive(t, prefix+": CountReady before native lock release", d.CountReady)
	if n, measured := d.Untaken(); n != 0 || !measured {
		t.Fatalf("%s: empty role queue has U=%d measured=%t, want measured zero", prefix, n, measured)
	}
	before := string(met.Text("envoy_role_lane_slow_consumers"))
	beforeErrors := len(linesIn(harness.logs.String(), "envoy nats async error", nil))
	publisher := testnats.Connect(t, harness.client.Connection().ConnectedUrl())
	t.Cleanup(publisher.Close)
	if err := publisher.Publish(contracts.RoleTopicPrefix+"post-cut-gauge", []byte("a real dropped arrival")); err != nil {
		t.Fatal(err)
	}
	if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	// The public callback has not been queued yet. Observe the native parser
	// after it incremented Dropped and parked on nc.mu, so releasing that lock
	// cannot let cleanup close the subscription before the real arrival.
	// The parser's frame is read by its shape, not by a line of nats.go, which
	// another version of it moves (parserParkedOnTheConnectionLock).
	testwait.Eventually(t, prefix+": native parse after the channel-full drop", func() bool {
		return slices.ContainsFunc(goroutinetest.Traces(), parserParkedOnTheConnectionLock)
	})
	// A channel-full parse queues its callback only after taking nc.mu.
	// CountReady is already proved independent of that lock; release it so
	// the actual callback can run, but hold the callback's return below.
	let()
	testwait.Receive(t, prefix+": actual native channel-full callback completion", completed)
	if after := string(met.Text("envoy_role_lane_slow_consumers")); after != before {
		t.Fatalf("%s: gauge changed after the terminal cut:\n%s\n%s", prefix, before, after)
	}
	letCallback()
	testwait.Receive(t, prefix+": native cleanup after release", d.CleanupDone)
	if !lane.client.CloseAndWait() {
		t.Fatal(prefix + ": callback writer did not finish before the close-settlement bound")
	}
	if len(linesIn(harness.logs.String(), "envoy nats async error", nil)) != beforeErrors {
		t.Fatal(prefix + ": callback emitted a false post-cut ERROR")
	}
	if strings.Contains(harness.logs.String(), roleLaneUndrainedLine) {
		t.Fatal(prefix + ": the empty role queue was reported untaken")
	}
}

// parserParkedOnTheConnectionLock reports whether trace is nats.go's parser parked inside
// (*Conn).processMsg on the connection's lock, nats.go's only sync.RWMutex that processMsg takes
// with Lock. processMsg takes it at three places, and for postCutSlowConsumerGaugeStaysFixed's
// arrival - no headers, to a subscription with no delivery limit - only at the slow-consumer
// branch, after it counted the message dropped.
func parserParkedOnTheConnectionLock(trace string) bool {
	lines := strings.Split(trace, "\n")
	for i, line := range lines {
		// A frame's line is followed by its file's line, then by its caller's frame.
		if strings.HasPrefix(strings.TrimSpace(line), "sync.(*RWMutex).Lock(") && i+2 < len(lines) &&
			strings.Contains(lines[i+2], "(*Conn).processMsg(") {
			return true
		}
	}
	return false
}
