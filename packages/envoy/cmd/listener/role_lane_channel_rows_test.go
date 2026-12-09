package main

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func copiedLaneValuesReportOnce(t *testing.T) {
	const prefix = "copied_lane_values_report_once"
	harness := newListenerDeliveryHarness(t)
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	var once sync.Once
	lane := laneOnHarness(t, harness, func(*nats.Msg) { once.Do(func() { close(entered) }); <-release }, newRoleForwarderLimited(harness.config, 1))
	publisher := testnats.Connect(t, harness.client.Connection().ConnectedUrl())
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
	lane, err := startRoleLane(config.Service{NATSURLs: []string{hold.URL()}, MachineID: "post-cut-gauge"}, nil, func(*nats.Msg) {}, f, met, harness.config.logger, start)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lane.client.Close)
	if lane.stopWatch != nil {
		t.Cleanup(lane.stopWatch)
	}
	conn := lane.client.Connection()
	callback := conn.Opts.AsyncErrorCB
	completed := make(chan int, 8)
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		callback(nc, sub, err)
		if errors.Is(err, nats.ErrSlowConsumer) {
			dropped, _ := sub.Dropped()
			completed <- dropped
		}
	})
	let := hold.HoldWriteLockUnfrozen(t, conn)
	t.Cleanup(let)
	d := lane.client.BeginRoleLaneDrain(time.Second)
	clk.AwaitArmedAt(t, prefix+": share timer before native cleanup", at.Add(700*time.Millisecond))
	clk.Set(at.Add(700 * time.Millisecond))
	testwait.Receive(t, prefix+": CountReady before native lock release", d.CountReady)
	before := string(met.Text("envoy_role_lane_slow_consumers"))
	beforeErrors := len(linesIn(harness.logs.String(), "envoy nats async error", nil))
	publisher := testnats.Connect(t, harness.client.Connection().ConnectedUrl())
	if err := publisher.Publish(contracts.RoleTopicPrefix+"post-cut-gauge", []byte("a real dropped arrival")); err != nil {
		t.Fatal(err)
	}
	if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if dropped := testwait.Receive(t, prefix+": actual callback completion", completed); dropped < 1 {
		t.Fatal(prefix + ": native Dropped did not grow")
	}
	if after := string(met.Text("envoy_role_lane_slow_consumers")); after != before {
		t.Fatalf("%s: gauge changed after the terminal cut:\n%s\n%s", prefix, before, after)
	}
	if len(linesIn(harness.logs.String(), "envoy nats async error", nil)) != beforeErrors {
		t.Fatal(prefix + ": callback emitted a false post-cut ERROR")
	}
	let()
	testwait.Receive(t, prefix+": native cleanup after release", d.CleanupDone)
	if strings.Contains(harness.logs.String(), roleLaneUndrainedLine) {
		t.Fatal(prefix + ": the empty role queue was reported untaken")
	}
}
