package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	natsgo "github.com/nats-io/nats.go"
)

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault in newRoleLaneHealthRig).
func TestTheSelfHealthProbeReportsALostDurableBeforeARefusedRoleLaneAndStillSendsTheLane(t *testing.T) {
	rig := newRoleLaneHealthRig(t, "role-lane-health-order")
	rig.stop()
	rig.revoke(t)
	waitFor(t, "the role lane to read the revocation", func() bool { return !rig.lane.CoreSubOK("notifications.role.>") })
	from := rig.traceFrom()
	err := checkSelfHealth(rig.caches, rig.lane, func() error { return natsgo.ErrConsumerNotFound }, nil)
	if !errors.Is(err, natsgo.ErrConsumerNotFound) || errors.Is(err, errRoleLaneInactive) {
		t.Fatalf("with the durable gone and the role lane refused, the probe returned %v; want the durable's error", err)
	}
	if !isUnrecoverableSelfHealthFailure(err, rig.client, rig.caches) {
		t.Fatalf("the monitor would not rebuild for %v", err)
	}
	if err := rig.lane.Conn.Flush(); err != nil {
		t.Fatalf("flush the role lane: %v", err)
	}
	if sent := rig.sent(from); sent != 2 {
		t.Fatalf("the probe sent the refused role lane's subscription %d times, want once in each of its two queue groups", sent)
	}
}

func TestARoleLaneFailureIsNeverOneTheMonitorRebuilds(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	laneClosed := fmt.Errorf("%w: sending it again failed: %w", errRoleLaneInactive, natsgo.ErrConnectionClosed)
	if isUnrecoverableSelfHealthFailure(laneClosed, client, nil) {
		t.Fatalf("the monitor would rebuild for the role lane's %v", laneClosed)
	}
	if !isUnrecoverableSelfHealthFailure(natsgo.ErrConnectionClosed, client, nil) {
		t.Fatal("the monitor would not rebuild for the main bus's closed connection; the check proves nothing")
	}
}

func TestARefusedRoleLaneDoesNotTurnFaultsTheRebuildRepairsIntoARestart(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	for _, row := range []struct {
		name        string
		repairs     bool
		wantStopped bool
	}{
		{name: "each rebuild repairs the durable", repairs: true, wantStopped: false},
		{name: "no rebuild repairs the durable", repairs: false, wantStopped: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &lockedBuffer{}
			var probes atomic.Int64
			var stopped atomic.Bool
			lost := false
			tickStarts := true
			probe := func() error {
				probes.Add(1)
				if tickStarts {
					lost = true
				}
				tickStarts = true
				if lost {
					return fmt.Errorf("durable consumer: %w", natsgo.ErrConsumerNotFound)
				}
				return errRoleLaneInactive
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				runSelfHealthMonitor(ctx, clock.Real(), logging.NewWithWriter("test", logs),
					probe,
					func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, nil) },
					client.Connected,
					func() error {
						if row.repairs {
							lost = false
						}
						tickStarts = false
						return nil
					},
					func() { stopped.Store(true) },
					roleLaneProbePeriod,
					3,
				)
			}()
			defer func() {
				cancel()
				<-done
			}()
			waitFor(t, "twenty probes, or the monitor stopping the listener", func() bool {
				return probes.Load() >= 20 || stopped.Load()
			})
			if got := stopped.Load(); got != row.wantStopped {
				t.Fatalf("the monitor stopped the listener: %v after %d probes, want %v; it logged:\n%s", got, probes.Load(), row.wantStopped, logs.String())
			}
			if strings.Contains(logs.String(), `"msg":"self-health recovered"`) {
				t.Fatalf("the monitor logged self-health recovered while the role lane stayed refused:\n%s", logs.String())
			}
		})
	}
}
