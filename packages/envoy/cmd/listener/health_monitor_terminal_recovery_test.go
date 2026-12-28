package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestRunSelfHealthMonitor_ResetsTheRestartCountWhenARepairLeavesOnlyAMissingBucket(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		faultReturns bool
	}{
		{name: "three more ticks with only the bucket missing keep the listener running"},
		{name: "three failed rebuilds right after the repair end the listener on the third", faultReturns: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const consumer = "listener-recovery-missing-bucket"
			client := setupTestNATS(t)
			handler := func(msg *natsgo.Msg) { _ = msg.Ack() }
			bindBoundDurable(t, client, consumer, handler)
			registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
			if err != nil {
				t.Fatalf("open interest registry: %v", err)
			}
			t.Cleanup(registry.StopWatch)
			waitForRegistry(t, registry)
			if err := client.JS().DeleteKeyValue(bus.RoleClaimBucket); err != nil {
				t.Fatalf("delete the role bucket: %v", err)
			}

			missing := &missingBuckets{}
			caches := listenerCaches(registry, nil, nil, missing)[:2]
			var logs logtest.Buffer
			logger := logging.NewWithWriter("test", &logs)
			var lastProbe, lastRebuild atomic.Pointer[error]
			var rebuilds atomic.Int32
			var terminated atomic.Bool
			clk := clocktest.New(time.Now())
			ctx, cancel := context.WithCancel(context.Background())
			probeDurable := func() error { return durableProbe(ctx, client, consumer) }
			done := make(chan struct{})
			go func() {
				defer close(done)
				runSelfHealthMonitor(ctx, clk, logger,
					func() error {
						checkCopiedBuckets(ctx, logger, client.JS(), []string{bus.InterestBucket, bus.RoleClaimBucket}, missing)
						err := checkSelfHealth(caches, nil, probeDurable, nil)
						if err == nil {
							err = missing.err()
						}
						lastProbe.Store(&err)
						return err
					},
					func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, caches) },
					client.Connected,
					func() error {
						err := rebuildListenerDependencies(ctx, client, caches, probeDurable, consumer, handler, nil, nil)
						lastRebuild.Store(&err)
						rebuilds.Add(1)
						return err
					},
					func() { terminated.Store(true) },
					monitorTestInterval,
					3,
				)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the monitor to return after its cancel", done)
			})

			tick := func() {
				t.Helper()
				clk.Set(clk.AwaitArmed(t, "the monitor to wait for its next tick", 1)[0])
				testwait.Until(t, "the monitor to finish its tick", func() (string, bool) {
					select {
					case <-done:
						return "the monitor returned", true
					default:
						return "the monitor working on its tick", len(clk.Armed()) != 0
					}
				})
			}
			requireRunning := func() {
				t.Helper()
				if terminated.Load() {
					t.Fatalf("the monitor terminated the listener after rebuild %d, its last probe answering %v; it logged:\n%s", rebuilds.Load(), *lastProbe.Load(), logs.String())
				}
			}
			requireFailedRebuild := func(rebuild int32) {
				t.Helper()
				if got := rebuilds.Load(); got != rebuild {
					t.Fatalf("rebuilds = %d, want %d; the monitor logged:\n%s", got, rebuild, logs.String())
				}
				if rebuildErr, probeErr := *lastRebuild.Load(), *lastProbe.Load(); rebuildErr == nil || !errors.Is(probeErr, errDurableUnbound) {
					t.Fatalf("rebuild %d answered %v over a probe that answered %v, want a failed rebuild of a durable another listener holds", rebuild, rebuildErr, probeErr)
				}
			}
			requireRepairedButForTheBucket := func() {
				t.Helper()
				if got := rebuilds.Load(); got != 3 {
					t.Fatalf("rebuilds = %d, want 3; the monitor logged:\n%s", got, logs.String())
				}
				var left *bucketsMissingError
				if rebuildErr, probeErr := *lastRebuild.Load(), *lastProbe.Load(); rebuildErr != nil || !errors.As(probeErr, &left) || !slices.Equal(left.buckets, []string{bus.RoleClaimBucket}) {
					t.Fatalf("rebuild 3 answered %v and the last probe %v, want a repair that leaves bucketsMissingError naming [%s]", rebuildErr, probeErr, bus.RoleClaimBucket)
				}
			}
			failTwoRebuilds := func(first int32) *bus.Client {
				t.Helper()
				if err := client.JS().DeleteConsumer(bus.Stream, consumer, natsgo.Context(testwait.Context(t))); err != nil {
					t.Fatalf("delete the durable: %v", err)
				}
				holder, _ := durableHeldElsewhere(t, client.Connection().ConnectedUrl(), consumer)
				for rebuild := first; rebuild < first+2; rebuild++ {
					tick()
					requireFailedRebuild(rebuild)
					requireRunning()
				}
				return holder
			}

			holder := failTwoRebuilds(1)
			bustest.Close(t, holder)
			awaitPushBound(t, client, consumer, false, "the server to release the other listener's binding")
			tick()
			requireRepairedButForTheBucket()
			requireRunning()
			if warned := logs.Lines(`"msg":"self-health probe after rebuild failed"`); !strings.Contains(warned, `"level":"WARN"`) || !strings.Contains(warned, "bucket "+bus.RoleClaimBucket) {
				t.Fatalf("the probe after the repair logged %q, want a WARN naming %s", warned, bus.RoleClaimBucket)
			}
			if recovered := logs.Lines(`"msg":"self-health recovered"`); recovered != "" {
				t.Fatalf("the monitor logged a recovery while the role bucket was missing:\n%s", recovered)
			}
			var state atomic.Pointer[listenerDeps]
			state.Store(&listenerDeps{client: client, consumer: consumer, caches: caches})
			recorder := httptest.NewRecorder()
			healthzHandler(&state, missing, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			var health listenerwire.Health
			if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
				t.Fatalf("read /healthz %q: %v", recorder.Body.String(), err)
			}
			if recorder.Code != http.StatusOK || health.Status != listenerwire.HealthDegraded || !slices.Equal(health.MissingBuckets, []string{bus.RoleClaimBucket}) {
				t.Fatalf("/healthz after the repair = %d %s, want 200 degraded naming [%s] alone", recorder.Code, recorder.Body.String(), bus.RoleClaimBucket)
			}

			if !row.faultReturns {
				for range 3 {
					tick()
					requireRepairedButForTheBucket()
					requireRunning()
				}
				return
			}
			failTwoRebuilds(4)
			tick()
			requireFailedRebuild(6)
			if !terminated.Load() {
				t.Fatalf("the monitor kept the listener running after three rebuilds left the returned fault; it logged:\n%s", logs.String())
			}
		})
	}
}
