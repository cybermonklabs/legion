package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/session"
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
		{"the interest reaper", interestReapInterval, func(p listenerPeriods) time.Duration { return p.interestReap }},
		{"the role claim reaper", defaultRoleClaimReapInterval, func(p listenerPeriods) time.Duration { return p.roleClaimReap }},
		{"the session reaper", defaultSessionReapInterval, func(p listenerPeriods) time.Duration { return p.sessionReap }},
		{"the session consumer sweep", defaultSessionConsumerSweepInterval, func(p listenerPeriods) time.Duration { return p.sessionConsumerSweep }},
		{"the kept role sweep", roleWakeInterval, func(p listenerPeriods) time.Duration { return p.keptRoleSweep }},
		{"the interest marker collector", interestMarkerInterval, func(p listenerPeriods) time.Duration { return p.interestMarkers }},
		{"the edge repositories' refresh", edgeRepositoryRefresh, func(p listenerPeriods) time.Duration { return p.edgeRepositories }},
		{"the listener-ready wake report", listenerReadyInterval, func(p listenerPeriods) time.Duration { return p.listenerReady }},
		{"the presence observer", listenerPresenceInterval, func(p listenerPeriods) time.Duration { return p.presence }},
		{"the private projects' refresh", privateProjectsRefresh, func(p listenerPeriods) time.Duration { return p.privateProjects }},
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
		{"the relay's longest redelivery delay", relayNakDelayMax, func(p listenerPeriods) time.Duration { return p.relayNakDelayMax }},
	}
	if fields := reflect.TypeFor[listenerPeriods]().NumField(); fields != len(loops) {
		t.Fatalf("listenerPeriods holds %d periods and this table %d: give each period a row", fields, len(loops))
	}
	defaults := listenerIntervals{sessionReap: defaultSessionReapInterval, roleClaimReap: defaultRoleClaimReapInterval, sessionConsumerSweep: defaultSessionConsumerSweepInterval}
	unset := listenerPeriodsUnder(0, defaults)
	for _, loop := range loops {
		if got := loop.of(unset); got != loop.production {
			t.Errorf("%s runs at %s with no cap, want production's %s", loop.name, got, loop.production)
		}
	}
	for _, limit := range []time.Duration{3 * time.Second, 5 * time.Second} {
		set := listenerPeriodsUnder(limit, defaults)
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

func TestReadPeriodCapTakesAPositiveDurationOrNothing(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]time.Duration{"": 0, " ": 0, "5s": 5 * time.Second, " 250ms ": 250 * time.Millisecond} {
		got, err := readPeriodCap(func(name string) (string, bool) { return value, name == periodCapEnvVar })
		if err != nil || got != want {
			t.Errorf("%s=%q reads %s, %v; want %s", periodCapEnvVar, value, got, err, want)
		}
	}
	if got, err := readPeriodCap(func(string) (string, bool) { return "", false }); err != nil || got != 0 {
		t.Errorf("an unset %s reads %s, %v; want no cap", periodCapEnvVar, got, err)
	}
	for _, value := range []string{"0", "0s", "-5s", "5", "five seconds"} {
		_, err := readPeriodCap(func(string) (string, bool) { return value, true })
		if err == nil || !strings.Contains(err.Error(), periodCapEnvVar) {
			t.Errorf("%s=%q: err = %v, want a refusal naming %s", periodCapEnvVar, value, err, periodCapEnvVar)
		}
	}
}
