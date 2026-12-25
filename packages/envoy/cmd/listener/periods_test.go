package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachListenerLoopRunsAtItsProductionPeriodUnlessTheCapIsShorter(t *testing.T) {
	t.Parallel()
	loops := []struct {
		name       string
		production time.Duration
		of         func(listenerPeriods) time.Duration
	}{
		{"the bus keeper", bus.DefaultKeepInterval, func(p listenerPeriods) time.Duration { return p.keep }},
		{"the bus's reread of the stream's subjects", bus.StreamSubjectsRefresh, func(p listenerPeriods) time.Duration { return p.streamSubjects }},
		{"the self-health monitor and its bucket monitor", listenerSelfHealthInterval, func(p listenerPeriods) time.Duration { return p.selfHealth }},
		{"the start's missing-bucket log", missingBucketLogInterval, func(p listenerPeriods) time.Duration { return p.missingBucketLog }},
		{"the line that names a missing store again", missingStoreLogEvery, func(p listenerPeriods) time.Duration { return p.missingStoreLog }},
		{"the interest reaper", interestReapInterval, func(p listenerPeriods) time.Duration { return p.interestReap }},
		{"the role claim reaper", defaultRoleClaimReapInterval, func(p listenerPeriods) time.Duration { return p.roleClaimReap }},
		{"the session reaper", defaultSessionReapInterval, func(p listenerPeriods) time.Duration { return p.sessionReap }},
		{"the session consumer sweep", defaultSessionConsumerSweepInterval, func(p listenerPeriods) time.Duration { return p.sessionConsumerSweep }},
		{"the kept role sweep", roleWakeInterval, func(p listenerPeriods) time.Duration { return p.keptRoleSweep }},
		{"the interest marker collector", interestMarkerInterval, func(p listenerPeriods) time.Duration { return p.interestMarkers }},
		{"the held interest rows' recheck", interestRowRecheckInterval, func(p listenerPeriods) time.Duration { return p.interestRowRecheck }},
		{"the edge repositories' refresh", edgeRepositoryRefresh, func(p listenerPeriods) time.Duration { return p.edgeRepositories }},
		{"the listener-ready wake report", listenerReadyInterval, func(p listenerPeriods) time.Duration { return p.listenerReady }},
		{"the presence observer", listenerPresenceInterval, func(p listenerPeriods) time.Duration { return p.presence }},
		{"the private projects' refresh", privateProjectsRefresh, func(p listenerPeriods) time.Duration { return p.privateProjects }},
		{"the line that says no private projects are known", privateProjectsUnknownLogEvery, func(p listenerPeriods) time.Duration { return p.privateProjectsUnknown }},
		{"the CI repairs' retry", ciRepairsRetry, func(p listenerPeriods) time.Duration { return p.ciRepairsRetry }},
		{"the CI repairs' retry after a denial", ciRepairsDeniedRetry, func(p listenerPeriods) time.Duration { return p.ciRepairsDeniedRetry }},
		{"the merge-state open's longest retry", mergeStateRetryMax, func(p listenerPeriods) time.Duration { return p.mergeStateRetryMax }},
		{"the merge-state publish", mergestate.PublishInterval, func(p listenerPeriods) time.Duration { return p.mergeStatePublish }},
		{"the merge-state scan", mergestate.ScanInterval, func(p listenerPeriods) time.Duration { return p.mergeStateScan }},
		{"the Legion agent registry open's longest retry", legionAgentRetryMaxWait, func(p listenerPeriods) time.Duration { return p.legionAgentsRetryMax }},
		{"the known-session sweep", session.KnownSessionSweepInterval, func(p listenerPeriods) time.Duration { return p.knownSessionSweep }},
		{"the known-session marker purge", kvchunk.MarkerGrace, func(p listenerPeriods) time.Duration { return p.knownSessionMarkerPurge }},
		{"the CI store's expiry retry", cistore.ExpiryRetry, func(p listenerPeriods) time.Duration { return p.ciExpiryRetry }},
		{"the CI store's expiry sweep", cistore.ExpirySweep, func(p listenerPeriods) time.Duration { return p.ciExpirySweep }},
		{"the relay's longest redelivery delay of an unresolved CI copy reference", relayNakDelayMax, func(p listenerPeriods) time.Duration { return p.relayCopyNakDelayMax }},
	}
	bounds := []struct {
		name       string
		production time.Duration
		of         func(listenerPeriods) time.Duration
	}{
		{"the period the self-health monitor's failure thresholds count in", listenerSelfHealthInterval, func(p listenerPeriods) time.Duration { return p.selfHealthWindow }},
	}
	if fields := reflect.TypeFor[listenerPeriods]().NumField(); fields != len(loops)+len(bounds) {
		t.Fatalf("listenerPeriods holds %d periods and this test %d: give each period a row", fields, len(loops)+len(bounds))
	}
	defaults := listenerIntervals{sessionReap: defaultSessionReapInterval, roleClaimReap: defaultRoleClaimReapInterval, sessionConsumerSweep: defaultSessionConsumerSweepInterval}
	unset := listenerPeriodsUnder(0, defaults)
	for _, loop := range append(loops, bounds...) {
		if got := loop.of(unset); got != loop.production {
			t.Errorf("%s runs at %s with no cap, want production's %s", loop.name, got, loop.production)
		}
	}
	for _, limit := range []time.Duration{3 * time.Second, 5 * time.Second} {
		set := listenerPeriodsUnder(limit, defaults)
		for _, bound := range bounds {
			if got := bound.of(set); got != bound.production {
				t.Errorf("%s is %s under a %s cap, want production's %s: a cap moves no deadline, window or threshold", bound.name, got, limit, bound.production)
			}
		}
		var longer, shorter int
		for _, loop := range loops {
			if got, want := loop.of(set), min(loop.production, limit); got != want {
				t.Errorf("%s runs at %s under a %s cap, want %s (production's %s)", loop.name, got, limit, want, loop.production)
			}
			if loop.production > limit {
				longer++
			} else {
				shorter++
			}
		}
		if longer == 0 || shorter == 0 {
			t.Fatalf("under a %s cap the table holds %d periods longer than it and %d no longer, want some of each", limit, longer, shorter)
		}
	}
}

func TestTheCapShortensOnlyTheConfiguredIntervalsLongerThanIt(t *testing.T) {
	t.Parallel()
	set := listenerPeriodsUnder(5*time.Second, listenerIntervals{sessionReap: 2 * time.Second, roleClaimReap: 10 * time.Minute, sessionConsumerSweep: 3 * time.Second})
	if set.sessionReap != 2*time.Second || set.roleClaimReap != 5*time.Second || set.sessionConsumerSweep != 3*time.Second {
		t.Fatalf("under a 5s cap the reapers and the sweep run at %s, %s and %s, want 2s, 5s and 3s", set.sessionReap, set.roleClaimReap, set.sessionConsumerSweep)
	}
}

func TestReadPeriodCapTakesADurationOfAtLeastTwoSecondsOrNothing(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]time.Duration{"": 0, " ": 0, "5s": 5 * time.Second, " 2s ": 2 * time.Second} {
		var logged bytes.Buffer
		got, err := readPeriodCap(slog.New(slog.NewTextHandler(&logged, nil)), func(name string) (string, bool) { return value, name == periodCapEnvVar })
		if err != nil || got != want {
			t.Errorf("%s=%q reads %s, %v; want %s", periodCapEnvVar, value, got, err, want)
		}
		warnings := strings.Count(logged.String(), "level=WARN msg=\""+periodCapEnvVar+" is set")
		if wantWarnings := min(int(want/time.Second), 1); warnings != wantWarnings || (want > 0 && !strings.Contains(logged.String(), "cap="+want.String())) {
			t.Errorf("%s=%q logged %q, want %d warning naming it and its value", periodCapEnvVar, value, logged.String(), wantWarnings)
		}
	}
	if got, err := readPeriodCap(slog.New(slog.DiscardHandler), func(string) (string, bool) { return "", false }); err != nil || got != 0 {
		t.Errorf("an unset %s reads %s, %v; want no cap", periodCapEnvVar, got, err)
	}
	for _, value := range []string{"0", "0s", "-5s", "5", "five seconds", "1999ms", "1s", "1ns"} {
		var logged bytes.Buffer
		_, err := readPeriodCap(slog.New(slog.NewTextHandler(&logged, nil)), func(string) (string, bool) { return value, true })
		if err == nil || !strings.Contains(err.Error(), periodCapEnvVar) || logged.Len() != 0 {
			t.Errorf("%s=%q: err = %v, logged %q; want a refusal naming %s and no warning", periodCapEnvVar, value, err, logged.String(), periodCapEnvVar)
		}
	}
}

func TestACapLeavesTheSelfHealthMonitorItsProductionFailureWindow(t *testing.T) {
	t.Parallel()
	const window = 3 * time.Second
	for _, row := range []struct {
		name      string
		connected bool
		capped    time.Duration
		want      int32
	}{
		{"three failures it cannot rebuild from", true, 300 * time.Millisecond, 30},
		{"twenty probes while disconnected", false, 300 * time.Millisecond, 200},
		{"three failures under a cap that does not divide the period", true, 2900 * time.Millisecond, 4},
		{"twenty probes while disconnected under a cap that does not divide the period", false, 2900 * time.Millisecond, 21},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				failed := errors.New("the probe failed")
				var probes atomic.Int32
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				terminatedAt := make(chan int32, 1)
				done := make(chan struct{})
				go func() {
					defer close(done)
					runSelfHealthMonitor(ctx, clock.Real(), logging.NewWithWriter("test", io.Discard),
						func() error { probes.Add(1); return failed },
						func(error) bool { return true },
						func() bool { return row.connected },
						func() error { return failed },
						func() { terminatedAt <- probes.Load() }, row.capped, window, 3)
				}()
				if got := testwait.Receive(t, "the monitor to terminate after "+row.name, terminatedAt); got != row.want {
					t.Fatalf("probing every %s, the monitor terminated after %d failed probes, want %d: the failures production's %s period allows",
						row.capped, got, row.want, window)
				}
				testwait.Receive(t, "the monitor to return after terminating", done)
			})
		})
	}
}
