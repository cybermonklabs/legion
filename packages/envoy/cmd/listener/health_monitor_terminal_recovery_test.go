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
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestRunSelfHealthMonitor_ResetsTheRestartCountWhenARepairLeavesOnlyAMissingBucket(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		machineID    string
		faultReturns bool
	}{
		{name: "three more ticks with only the bucket missing keep the listener running", machineID: "recovery-missing-bucket-stays"},
		{name: "three failed rebuilds right after the repair end the listener on the third", machineID: "recovery-missing-bucket-returns", faultReturns: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			allowed := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{">"}},
				Subscribe: testnats.GrantRules{Allow: []string{">"}},
			}}
			server := testnats.StartGranted(t, allowed)
			handle := func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }
			rig := newReceiverRigAs(t, server.URL(), server.URL(), seed, row.machineID, "pod-a", handle, testReceiveTiming(), productionLeaseConfig())
			rig.lease.now = clocktest.New(time.Now()).Now
			rig.lease.Start(context.Background(), nil)
			rig.receiver.Start(nil)
			rig.awaitState(t, receiveActive, 10*time.Second)

			missing := &missingBuckets{}
			deps := openHealthzDeps(t, rig.client, rig.receiver)
			deps.caches = listenerCaches(deps.registry, deps.sessions, nil, missing)
			if err := rig.client.JS().DeleteKeyValue(bus.RoleClaimBucket); err != nil {
				t.Fatalf("delete the role bucket: %v", err)
			}

			refusing := allowed
			refusing.Grant.Publish.Deny = []string{
				"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + rig.consumer,
				"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + rig.consumer + ".>",
				"$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + rig.consumer,
			}

			copied := []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket}
			var logs logtest.Buffer
			logger := logging.NewWithWriter("test", &logs)
			var lastProbe, lastRebuild atomic.Pointer[error]
			var rebuilds atomic.Int32
			var terminated atomic.Bool
			clk := clocktest.New(time.Now())
			ctx, cancel := context.WithCancel(context.Background())
			probeDurable := func() error { return rig.receiver.probe(ctx) }
			done := make(chan struct{})
			go func() {
				defer close(done)
				runSelfHealthMonitor(ctx, clk, logger,
					func() error {
						err := probeSelfHealth(ctx, logger, rig.client.JS(), copied, nil, missing, deps.caches, nil, probeDurable)
						lastProbe.Store(&err)
						return err
					},
					func(err error) bool { return isUnrecoverableSelfHealthFailure(err, rig.client, deps.caches) },
					rig.client.Connected,
					func() error {
						err := rebuildListenerDependencies(ctx, rig.client, deps.caches, probeDurable, rig.receiver.resubscribe)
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
				if rebuildErr, probeErr := *lastRebuild.Load(), *lastProbe.Load(); (!errors.Is(rebuildErr, bus.ErrPublishDenied) && !errors.Is(rebuildErr, natsgo.ErrPermissionViolation)) || !errors.Is(probeErr, natsgo.ErrConsumerNotFound) {
					t.Fatalf("rebuild %d answered %v over a probe that answered %v, want a refused durable create over a missing durable", rebuild, rebuildErr, probeErr)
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
			failTwoRebuilds := func(first int32) {
				t.Helper()
				server.Regrant(t, refusing)
				if err := rig.client.JS().DeleteConsumer(bus.Stream, rig.consumer, natsgo.Context(testwait.Context(t))); err != nil {
					t.Fatalf("delete the durable: %v", err)
				}
				for rebuild := first; rebuild < first+2; rebuild++ {
					tick()
					requireFailedRebuild(rebuild)
					requireRunning()
				}
			}

			failTwoRebuilds(1)
			server.Regrant(t, allowed)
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
			state.Store(deps)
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
