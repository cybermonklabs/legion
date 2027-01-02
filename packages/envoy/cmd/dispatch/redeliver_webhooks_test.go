package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const replicasTestClientID = "Iv1.replicas"

// Ported from main's test of the same name (cmd/dispatch/stream_replicas_test.go:25-71 at
// 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa), whose command ensured the bucket at each open
// (redeliver.OpenState with ENVOY_NATS_REPLICAS, main's cmd/dispatch/redeliver.go:52-57,143). Here
// the replica setting is the listener's, read as the listener's command reads it. Fails at
// 3fc727af, whose command opened the bucket without raising it, and with the control that opens it
// so again (controls/round2/4a-bucket.patch).
//
// If this test fails because it is brittle, delete it.
func TestRedeliverWebhooksRaisesAnR1RedeliveryBucketToTheReplicaSetting(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client := envoybustest.TestClient(t, cluster.URL(), envoybustest.AnsweredOnTheWallClock(t, envoybustest.WithEnvironment(bootEnvironment(nil).lookup))...)
	conn := client.Connection()
	buckets, err := conn.JetStream(natsgo.MaxWait(envoybustest.RequestTimeout))
	if err != nil {
		t.Fatalf("open the JetStream context the listener's sweep uses: %v", err)
	}
	start := time.Now()
	_, err = redeliver.OpenState(t.Context(), conn, buckets, 1)
	elapsed := time.Since(start)
	if err != nil {
		for i, server := range cluster.Servers {
			t.Logf("member %s logged:\n%s", cluster.Name(i), server.Log())
		}
		t.Fatalf("create the R1 redelivery bucket: %v (the call took %s)", err, elapsed.Round(time.Millisecond))
	}
	cluster.AwaitBucket(t, envoybustest.WebhookRedeliveryBucket)
	js := cluster.JetStream(t)
	stream := "KV_" + envoybustest.WebhookRedeliveryBucket
	if info := testnats.AwaitSettledStream(t, js, stream); testnats.Copies(info.Cluster) != 1 {
		t.Fatalf("the redelivery bucket has %d copies, want 1", testnats.Copies(info.Cluster))
	}
	key, pemText := githubtest.Key(t)
	github := githubtest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
	database := storetest.Open(t)

	var stdout logtest.Buffer
	var stderr bytes.Buffer
	code := redeliverWebhooks(t.Context(), []string{"--since", "1h", "--dry-run"}, envGetter(map[string]string{
		"NATS_URLS":                cluster.URL(),
		"DATABASE_URL":             database.Pool.Config().ConnString(),
		"XDG_CONFIG_HOME":          t.TempDir(),
		"DISPATCH_APP_CLIENT_ID":   replicasTestClientID,
		"DISPATCH_APP_PEM_B64":     pemText,
		"DISPATCH_GITHUB_API_BASE": github.URL(),
		"ENVOY_NATS_REPLICAS":      "3",
	}), &stdout, &stderr, envoybustest.Logger(t))
	if code != 0 {
		t.Fatalf("redeliver-webhooks --dry-run: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if info := testnats.AwaitSettledStream(t, js, stream); info.Config.Replicas != 3 || testnats.Copies(info.Cluster) != 3 {
		t.Fatalf("the redelivery bucket has replicas %d with %d copies, want 3", info.Config.Replicas, testnats.Copies(info.Cluster))
	}
}

// Main's envoy-dispatch redeliver-webhooks made the webhook redelivery bucket where none was
// (redeliver.OpenState, main's internal/dispatch/redeliver/sweep.go:63-68), so a manual run worked
// before any scheduled sweep had run. Here no listener has made the bucket, and the command must
// make it and sweep. Fails at 3fc727af, whose command exited 1 ("no webhook redelivery bucket"),
// and with the control that opens the bucket without making it (controls/round2/4a-bucket.patch).
func TestRedeliverWebhooksSinceMakesAMissingRedeliveryBucket(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	key, pemText := githubtest.Key(t)
	github := githubtest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
	// Inside the window the command reads (--since 1h), not on its edge: the command reads its own
	// clock later than this line, so a delivery an hour old here is outside the window there.
	github.Record(githubtest.Attempt{GUID: "guid-no-bucket", Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-30*time.Minute))
	database := storetest.Open(t)
	var stdout, stderr strings.Builder
	code := redeliverWebhooks(t.Context(), []string{"--since", "1h", "--dry-run"}, envGetter(map[string]string{
		"NATS_URLS": url, "DATABASE_URL": database.Pool.Config().ConnString(), "XDG_CONFIG_HOME": t.TempDir(),
		"DISPATCH_APP_CLIENT_ID": replicasTestClientID, "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": github.URL(),
	}), &stdout, &stderr, envoybustest.Logger(t))
	if code != 0 || !strings.Contains(stdout.String(), "guid-no-bucket") {
		t.Fatalf("redeliver-webhooks --since --dry-run with no bucket: exit %d, stdout %q, stderr %q; want 0 and the failed delivery decided", code, stdout.String(), stderr.String())
	}
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.KeyValue(envoybustest.WebhookRedeliveryBucket); err != nil {
		t.Fatalf("after the run the redelivery bucket: %v, want the one the command made", err)
	}
}

// Main's envoy-dispatch redeliver-webhooks --continuous took the sweep's database lease itself
// (main's cmd/dispatch/redeliver.go:202-219), so it swept while no Dispatch server ran. Here the
// listener's sweep sends only while a Dispatch keeps its gate open; with no server, the command
// must keep it open itself, sweep, redeliver the failed delivery, exit 0, and hand the gate back
// closed. The test reads GitHub's redelivery requests at continuousRunBound whether or not the run
// has ended, so a run whose sweep no gate let out fails that assertion, not a wait; it then ends a
// run still going by its context. Fails at 3fc727af, whose command waited for a gate that no
// process opened, and with the control that keeps no gate (controls/round2/4b-gate.patch).
func TestRedeliverWebhooksContinuousRunsWithNoDispatchServer(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	failed := h.webhook.Record(githubtest.Attempt{GUID: "guid-continuous", Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour))
	env := envGetter(map[string]string{
		"DATABASE_URL": h.pool.Config().ConnString(), "NATS_URLS": h.natsURL, "XDG_CONFIG_HOME": t.TempDir(),
		"DISPATCH_APP_CLIENT_ID": handoffClientID, "DISPATCH_APP_PEM_B64": h.pem, "DISPATCH_GITHUB_API_BASE": h.webhook.URL(),
	})
	var stdout, stderr strings.Builder
	runCtx, giveUp := context.WithCancelCause(t.Context())
	defer giveUp(nil)
	ended := make(chan int, 1)
	natsLog := envoybustest.Logger(t)
	go func() {
		ended <- redeliverWebhooks(runCtx, []string{"--continuous"}, env, &stdout, &stderr, natsLog)
	}()
	code, done := testwait.Within(ended, continuousRunBound)
	if requests := h.webhook.Requests(); !slices.Contains(requests, failed.ID) {
		t.Errorf("within %s the run asked GitHub to redeliver %v (run ended: %t), want the failed delivery %d: no gate let its sweep out",
			continuousRunBound, requests, done, failed.ID)
	}
	if !done {
		giveUp(errRunPastItsBound)
		if _, stopped := testwait.Within(ended, cancelledRunBound); !stopped {
			t.Fatalf("redeliver-webhooks --continuous did not end within %s of its context's cancel", cancelledRunBound)
		}
		t.Fatalf("redeliver-webhooks --continuous with no Dispatch server did not end within %s; it should sweep once and hand the gate back", continuousRunBound)
	}
	if code != 0 {
		t.Fatalf("redeliver-webhooks --continuous with no Dispatch server exited %d:\n%s\n%s", code, stdout.String(), stderr.String())
	}
	if gate, _, err := redeliver.ReadGate(h.state, ""); err != nil || gate.Open(time.Now()) {
		t.Errorf("after the run the gate is %+v (%v), want it handed back closed", gate, err)
	}
}

// Ported from main's TestRedeliverUntilCompleteEndsOnceItsNATSConnectionIsClosedForGood
// (cmd/dispatch/redeliver_continuous_test.go:139-166 at
// 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa): main's continuous run ended once NATS closed its
// connection for good (main's cmd/dispatch/redeliver.go:214-238). Here the run's GitHub closes the
// connection at the first redelivery request, and the run must end with errRedeliveryNATSClosed.
// A run still going at shortRunBound is ended by its context, so the assertion is on the error the
// run answers, not on a wait: a run that watched no close answers the test's own cause. Fails at
// 3fc727af, whose continuous run watched no close, and with the control that drops the watch
// (controls/round2/4c-closed.patch).
func TestRedeliverUntilCompleteEndsOnceItsNATSConnectionIsClosedForGood(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	client := connectSettingsBus(t, h.natsURL)
	var closedAt atomic.Pointer[time.Time]
	h.webhook.SetRedeliver(func(githubtest.Attempt) int {
		client.Close()
		now := time.Now()
		closedAt.CompareAndSwap(nil, &now)
		return http.StatusOK
	})
	for _, guid := range []string{"guid-close-0", "guid-close-1"} {
		h.webhook.Record(githubtest.Attempt{GUID: guid, Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour))
	}
	logger := slog.New(slog.NewTextHandler(t.Output(), nil))
	sweeper, err := localSweeper(t.Context(), client, h.pool, h.limits, &auth.AppConfig{ClientID: handoffClientID, PEM: h.pem}, h.webhook.URL(), h.hook,
		ensureRedeliveryBucket(client, 1), true, logger, &redeliver.Sightings{})
	if err != nil {
		t.Fatal(err)
	}
	sweeper.Holder = "close-test"
	callers, err := h.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For(jobs[jobRedeliveryGate].callers[0])
	if err != nil {
		t.Fatal(err)
	}
	gate := newRedeliveryGate(leases, newHoldCarry(client, h.limits, h.hook))
	runCtx, giveUp := context.WithCancelCause(t.Context())
	defer giveUp(nil)
	ended := make(chan error, 1)
	began := time.Now()
	go func() { ended <- redeliverUntilComplete(runCtx, sweeper, gate, client.Conn) }()
	err, done := testwait.Within(ended, shortRunBound)
	if !done {
		giveUp(errRunPastItsBound)
		if err, done = testwait.Within(ended, cancelledRunBound); !done {
			t.Fatalf("the continuous run did not end within %s of its context's cancel", cancelledRunBound)
		}
	}
	if !errors.Is(err, errRedeliveryNATSClosed) {
		closed := "GitHub got no redelivery request, so the connection was not closed"
		if at := closedAt.Load(); at != nil {
			closed = fmt.Sprintf("GitHub closed the run's NATS connection %s after the run began", at.Sub(began))
		}
		t.Errorf("the run answered %v, want %v; %s", err, errRedeliveryNATSClosed, closed)
	}
}

// continuousRunBound bounds a continuous run that hands the gate back: its passes, which a first
// gate read lets out at once (awaitGate) and which sweep a delivery or two, and its hand-back, which
// ends within gateHandBackBound; TestRedeliverWebhooksContinuousRunsWithNoDispatchServer's case cap
// is 120 s (bazel/casecap/fragments/packages/envoy/cmd/dispatch/dispatch_test.tsv). shortRunBound
// bounds a run whose hand-back fails at its first step, under the default case cap of 60 s.
// cancelledRunBound bounds a run the test ended by its context after one of those bounds; it
// bounds only the report of a test that has failed.
const (
	continuousRunBound = gateHandBackBound + 30*time.Second
	shortRunBound      = 45 * time.Second
	cancelledRunBound  = 15 * time.Second
)

// errRunPastItsBound is the cause with which a test ends a run still going at its bound.
var errRunPastItsBound = errors.New("the test ended the run at its bound")

// Main's continuous run swept under the sweep's database lease (duty.Leases, main's
// cmd/dispatch/redeliver.go:202-219 at 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa), and left nothing
// fenced as it ended. Here the run keeps the listener's gate open and hands the earlier sweep's lease
// back as it ends (redeliveryGate.handBack); a hand-back that fails leaves the earlier sweep's passes
// fenced, so the run must fail, naming `envoy-dispatch redelivery-handoff`, which the command prints
// as it exits 1 (redeliverWebhooks). The listener's bucket cannot be opened once GitHub has the
// redelivery request, so the hand-back cannot close the gate. Fails at fc878f95, whose run logged
// the failure and answered nil, so the command exited 0, and with the control that drops the
// failure again (controls/round4/3-handback.patch).
func TestAContinuousRunWhoseHandBackFailsFailsNamingTheHandoff(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	client := connectSettingsBus(t, h.natsURL)
	var gone atomic.Bool
	h.webhook.SetRedeliver(func(githubtest.Attempt) int {
		gone.Store(true)
		return http.StatusOK
	})
	h.webhook.Record(githubtest.Attempt{GUID: "guid-hand-back", Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour))
	logger := slog.New(slog.NewTextHandler(t.Output(), nil))
	sweeper, err := localSweeper(t.Context(), client, h.pool, h.limits, &auth.AppConfig{ClientID: handoffClientID, PEM: h.pem}, h.webhook.URL(), h.hook,
		ensureRedeliveryBucket(client, 1), true, logger, &redeliver.Sightings{})
	if err != nil {
		t.Fatal(err)
	}
	sweeper.Holder = "hand-back-test"
	callers, err := h.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For(jobs[jobRedeliveryGate].callers[0])
	if err != nil {
		t.Fatal(err)
	}
	carry := newHoldCarry(client, h.limits, h.hook)
	open := carry.open
	carry.open = func(ctx context.Context) (bus.KeyValue, error) {
		if gone.Load() {
			return bus.KeyValue{}, errors.New("the test took the listener's bucket away")
		}
		return open(ctx)
	}
	gate := newRedeliveryGate(leases, carry)
	gate.logger = logger
	ended := make(chan error, 1)
	go func() { ended <- redeliverUntilComplete(t.Context(), sweeper, gate, client.Conn) }()
	err, ok := testwait.Within(ended, shortRunBound)
	if !ok {
		t.Fatalf("the continuous run did not end within %s of its start", shortRunBound)
	}
	if !gone.Load() {
		t.Fatalf("UNKNOWN: the run answered %v before GitHub got the redelivery request", err)
	}
	if err == nil || !strings.Contains(err.Error(), "envoy-dispatch redelivery-handoff") {
		t.Fatalf("the run answered %v, want the failed hand-back naming envoy-dispatch redelivery-handoff", err)
	}
}

// A gate that gives up the earlier sweep's lease, since it cannot write the gate, keeps the fence
// (redeliveryGate.release), as one that loses the lease does: the earlier sweep's passes stay
// fenced until a hand-back. A continuous run that ends before the gate takes the lease again and
// hands it back must fail naming `envoy-dispatch redelivery-handoff`, as after a failed hand-back,
// since redeliverUntilComplete joins the gate's handBackErr into its answer and the command exits
// 1. Here the listener's bucket cannot be opened once the gate is open, so gateGiveUpAfter renewals
// in a row write no gate and the gate gives up; the run's context ends during gateGiveUpWait, before
// a retake. Fails at 565d02db, whose release left handBackErr nil, so the run answered nil and the
// command exited 0, and with the control that drops the assignment
// (controls/round4/5-gave-up.patch).
func TestAGateThatGivesUpTheLeaseBeforeTheRunEndsFailsNamingTheHandoff(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	client := connectSettingsBus(t, h.natsURL)
	callers, err := h.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For(jobs[jobRedeliveryGate].callers[0])
	if err != nil {
		t.Fatal(err)
	}
	carry := newHoldCarry(client, h.limits, h.hook)
	open := carry.open
	var broken atomic.Bool
	var failed atomic.Int64
	carry.open = func(ctx context.Context) (bus.KeyValue, error) {
		if broken.Load() {
			failed.Add(1)
			return bus.KeyValue{}, errors.New("the test took the listener's bucket away")
		}
		return open(ctx)
	}
	gate := newRedeliveryGate(leases, carry)
	gate.logger = slog.New(slog.NewTextHandler(t.Output(), nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go gate.run(ctx)
	testwait.Eventually(t, "the gate to open", func() bool {
		state, _, err := redeliver.ReadGate(h.state, h.hook)
		return err == nil && state.Open(time.Now())
	})
	broken.Store(true)
	// gateGiveUpAfter renewals that cannot open the bucket, and then release's own try to close the
	// gate, which comes after the gate gives up.
	testwait.Eventually(t, "the gate to give up the earlier sweep's lease", func() bool { return failed.Load() > gateGiveUpAfter })
	gaveUp := time.Now()
	cancel()
	testwait.Receive(t, "the gate to stop once the run ends", (<-chan struct{})(gate.stopped))
	if since := time.Since(gaveUp); since >= gateGiveUpWait {
		t.Fatalf("UNKNOWN: the gate stopped %s after it gave up, not within %s, so it may have taken the lease again", since, gateGiveUpWait)
	}
	if err := gate.handBackErr; err == nil || !strings.Contains(err.Error(), "envoy-dispatch redelivery-handoff") {
		t.Fatalf("the gate that gave up the lease with its fence in place left %v, want an error naming envoy-dispatch redelivery-handoff", err)
	}
}
