package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/mergestate"
)

func TestEachDispatchLoopRunsAtItsProductionPeriodUnlessTheCapIsShorter(t *testing.T) {
	t.Parallel()
	loops := []struct {
		name       string
		production time.Duration
		of         func(dispatchPeriods) time.Duration
	}{
		{"the bus keeper", bus.DefaultKeepInterval, func(p dispatchPeriods) time.Duration { return p.keep }},
		{"the bus's reread of the stream's subjects", bus.StreamSubjectsRefresh, func(p dispatchPeriods) time.Duration { return p.streamSubjects }},
		{"the stream presence check", streamFollowEvery, func(p dispatchPeriods) time.Duration { return p.streamPresence }},
		{"the legacy CI reconcile", cireconcile.Interval, func(p dispatchPeriods) time.Duration { return p.ciReconcile }},
		{"the legacy CI verify pass", cireconcile.VerifyInterval, func(p dispatchPeriods) time.Duration { return p.ciVerify }},
		{"the webhook redelivery sweep", redeliver.Interval, func(p dispatchPeriods) time.Duration { return p.redelivery }},
		{"the delivery reconcile", delivery.ReconcileInterval, func(p dispatchPeriods) time.Duration { return p.deliveryReconcile }},
		{"the merge window's repair pass", delivery.WindowReconcileInterval, func(p dispatchPeriods) time.Duration { return p.windowReconcile }},
		{"the owed-settlement resume pass", docs.SettlementResumeInterval, func(p dispatchPeriods) time.Duration { return p.settlementResume }},
		{"the API-use publish", githubrateevents.Interval, func(p dispatchPeriods) time.Duration { return p.gitHubRatePublish }},
		{"the private-projects writer", privateprojects.Interval, func(p dispatchPeriods) time.Duration { return p.privateProjects }},
		{"the merge-state reader", mergestate.PassInterval, func(p dispatchPeriods) time.Duration { return p.mergeStateReader }},
		{"the CI record watch's longest retry", delivery.RecordWatchLastRetry, func(p dispatchPeriods) time.Duration { return p.recordWatchLastRetry }},
		{"the outbox's kept-copy expiry pass", outbox.KeptExpiryReadEvery, func(p dispatchPeriods) time.Duration { return p.keptExpiry }},
		{"the outbox's longest retry", retry.MaxDelay, func(p dispatchPeriods) time.Duration { return p.outboxRetryMax }},
	}
	if fields := reflect.TypeFor[dispatchPeriods]().NumField(); fields != len(loops) {
		t.Fatalf("dispatchPeriods holds %d periods and this table %d: give each period a row", fields, len(loops))
	}
	unset := resolveWith(t, nil)
	if unset.PeriodCap != 0 {
		t.Fatalf("%s reads %s unset, want no cap", periodCapSetting, unset.PeriodCap)
	}
	unsetPeriods := unset.loopPeriods()
	for _, loop := range loops {
		if got := loop.of(unsetPeriods); got != loop.production {
			t.Errorf("%s runs at %s with no cap, want production's %s", loop.name, got, loop.production)
		}
	}
	var longer, shorter int
	for _, limit := range []time.Duration{3 * time.Second, 5 * time.Second} {
		set := resolveWith(t, map[string]string{periodCapSetting: limit.String()})
		if set.PeriodCap != limit {
			t.Fatalf("%s reads %s at %s", periodCapSetting, set.PeriodCap, limit)
		}
		setPeriods := set.loopPeriods()
		for _, loop := range loops {
			if got, want := loop.of(setPeriods), min(loop.production, limit); got != want {
				t.Errorf("%s runs at %s under a %s cap, want %s (production's %s)", loop.name, got, limit, want, loop.production)
			}
			if loop.production > limit {
				longer++
			} else {
				shorter++
			}
		}
		if got := set.ciReconcilePassTimeout(); got != cireconcile.Interval {
			t.Errorf("one legacy CI reconcile pass is bounded at %s under a %s cap, want production's %s: the cap moves no deadline", got, limit, cireconcile.Interval)
		}
	}
	if longer == 0 || shorter == 0 {
		t.Fatalf("the caps found %d periods longer than themselves and %d no longer, want some of each", longer, shorter)
	}
}

func TestTheCapShortensATestHooksPeriodOnlyWhereItIsLonger(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", periodCapSetting: "5s",
		"DISPATCH_TEST_REDELIVERY_INTERVAL": "10s", "DISPATCH_TEST_STREAM_KEEP_PERIOD": "2s"})
	if periods := boot.loopPeriods(); periods.redelivery != 5*time.Second || periods.keep != 2*time.Second {
		t.Fatalf("under a 5s cap the redelivery sweep runs at %s and the keeper at %s, want 5s and the test hook's 2s", periods.redelivery, periods.keep)
	}
}

func TestDispatchPeriodCapRefusesAnythingButAPositiveDuration(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"0", "0s", "-5s", "5", "five seconds"} {
		refusedWith(t, map[string]string{periodCapSetting: value}, periodCapSetting)
	}
	if boot := resolveWith(t, map[string]string{periodCapSetting: " "}); boot.PeriodCap != 0 {
		t.Errorf("a blank %s reads %s, want no cap", periodCapSetting, boot.PeriodCap)
	}
}
