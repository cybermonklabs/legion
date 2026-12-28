package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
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
		{"the webhook redelivery sweep", redeliver.Interval, func(p dispatchPeriods) time.Duration { return p.redelivery }},
		{"the delivery reconcile", delivery.ReconcileInterval, func(p dispatchPeriods) time.Duration { return p.deliveryReconcile }},
		{"the owed-settlement resume pass", docs.SettlementResumeInterval, func(p dispatchPeriods) time.Duration { return p.settlementResume }},
		{"the API-use publish", githubrateevents.Interval, func(p dispatchPeriods) time.Duration { return p.gitHubRatePublish }},
		{"the private-projects writer", privateprojects.Interval, func(p dispatchPeriods) time.Duration { return p.privateProjects }},
		{"the merge-state reader", mergestate.PassInterval, func(p dispatchPeriods) time.Duration { return p.mergeStateReader }},
		{"the CI record watch's longest retry", delivery.RecordWatchLastRetry, func(p dispatchPeriods) time.Duration { return p.recordWatchLastRetry }},
		{"the CI record revision watch's longest retry", cistore.RevisionsLastRetry, func(p dispatchPeriods) time.Duration { return p.revisionWatchLastRetry }},
		{"the outbox's kept-copy expiry pass", outbox.KeptExpiryReadEvery, func(p dispatchPeriods) time.Duration { return p.keptExpiry }},
		{"the line that names a missing store again", missingStoreLogEvery, func(p dispatchPeriods) time.Duration { return p.missingStoreLog }},
		{"the outbox's and the delivery relay's longest retry", retry.MaxDelay, func(p dispatchPeriods) time.Duration { return p.retryMax }},
	}
	overrides := []struct {
		name       string
		production time.Duration
		of         func(dispatchPeriods) time.Duration
	}{
		{"the legacy CI verify loop", cireconcile.VerifyInterval, func(p dispatchPeriods) time.Duration { return p.ciVerify }},
		{"the merge window's reconcile", delivery.WindowReconcileInterval, func(p dispatchPeriods) time.Duration { return p.windowReconcile }},
	}
	bounds := []struct {
		name       string
		production time.Duration
		of         func(dispatchPeriods) time.Duration
	}{
		{"the legacy CI reconcile's pass bound", cireconcile.Interval, func(p dispatchPeriods) time.Duration { return p.ciReconcileBound }},
		{"the delivery reconcile's pass bound", delivery.ReconcileInterval, func(p dispatchPeriods) time.Duration { return p.deliveryReconcileBound }},
	}
	if fields := reflect.TypeFor[dispatchPeriods]().NumField(); fields != len(loops)+len(overrides)+len(bounds) {
		t.Fatalf("dispatchPeriods holds %d periods and this test %d: give each period a row", fields, len(loops)+len(overrides)+len(bounds))
	}
	unset := resolveWith(t, nil)
	if unset.PeriodCap != 0 {
		t.Fatalf("%s reads %s unset, want no cap", periodCapSetting, unset.PeriodCap)
	}
	unsetPeriods := unset.loopPeriods()
	for _, loop := range append(loops, bounds...) {
		if got := loop.of(unsetPeriods); got != loop.production {
			t.Errorf("%s runs at %s with no cap, want production's %s", loop.name, got, loop.production)
		}
	}
	for _, loop := range overrides {
		if got := loop.of(unsetPeriods); got != 0 {
			t.Errorf("%s is given %s with no test setting, want 0: a period of its own ends the loop's other waits", loop.name, got)
		}
	}
	var longer, shorter int
	for _, limit := range []time.Duration{3 * time.Second, 5 * time.Second, 10 * time.Second} {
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
		for _, loop := range overrides {
			if got, want := loop.of(setPeriods), min(loop.production, limit); got != want {
				t.Errorf("%s is given %s under a %s cap, want %s", loop.name, got, limit, want)
			}
		}
		for _, bound := range bounds {
			if got := bound.of(setPeriods); got != bound.production {
				t.Errorf("%s is %s under a %s cap, want production's %s: the cap moves no deadline", bound.name, got, limit, bound.production)
			}
		}
	}
	if longer == 0 || shorter == 0 {
		t.Fatalf("the caps found %d periods longer than themselves and %d no longer, want some of each", longer, shorter)
	}
}

func TestTheCapShortensATestHooksPeriodOnlyWhereItIsLonger(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", periodCapSetting: "5s",
		"DISPATCH_TEST_REDELIVERY_INTERVAL": "10s", "DISPATCH_TEST_STREAM_KEEP_PERIOD": "2s", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "10s"})
	periods := boot.loopPeriods()
	if periods.redelivery != 5*time.Second || periods.keep != 2*time.Second {
		t.Fatalf("under a 5s cap the redelivery sweep runs at %s and the keeper at %s, want 5s and the test hook's 2s", periods.redelivery, periods.keep)
	}
	if periods.deliveryReconcile != 5*time.Second || periods.deliveryReconcileBound != 10*time.Second {
		t.Fatalf("under a 5s cap the delivery reconcile runs at %s with passes bound at %s, want 5s and the test hook's 10s", periods.deliveryReconcile, periods.deliveryReconcileBound)
	}
}

func TestTheLeaseIntervalPacesEachLoopWithNoSettingOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		limit string
		want  time.Duration
	}{{"", 4 * time.Second}, {"3s", 3 * time.Second}, {"10s", 4 * time.Second}} {
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_LEASE_INTERVAL": "4s", periodCapSetting: row.limit})
		periods := boot.loopPeriods()
		if periods.ciVerify != row.want || periods.windowReconcile != row.want || periods.settlementResume != row.want {
			t.Errorf("with a lease interval of 4s and a cap of %q the CI verify loop is given %s, the merge window's reconcile %s and the owed-settlement resume %s, want %s each",
				row.limit, periods.ciVerify, periods.windowReconcile, periods.settlementResume, row.want)
		}
	}
	own := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_LEASE_INTERVAL": "4s", "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": "2s"})
	if got := own.loopPeriods().settlementResume; got != 2*time.Second {
		t.Errorf("the owed-settlement resume runs at %s beside a lease interval of 4s, want its own setting's 2s", got)
	}
}

func TestDispatchPeriodCapRefusesADurationUnderTwoSeconds(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"0", "0s", "-5s", "5", "five seconds", "1999ms", "1s", "1ns"} {
		refusedWith(t, map[string]string{periodCapSetting: value}, periodCapSetting)
	}
	if boot := resolveWith(t, map[string]string{periodCapSetting: "2s"}); boot.PeriodCap != 2*time.Second {
		t.Errorf("%s=2s reads %s, want 2s", periodCapSetting, boot.PeriodCap)
	}
	if boot := resolveWith(t, map[string]string{periodCapSetting: " "}); boot.PeriodCap != 0 {
		t.Errorf("a blank %s reads %s, want no cap", periodCapSetting, boot.PeriodCap)
	}
}
