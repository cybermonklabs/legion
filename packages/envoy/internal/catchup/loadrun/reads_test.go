//go:build catchupload

package loadrun

import (
	"testing"
	"time"
)

func storedRun(t *testing.T, replicas int, total float64, tenTimes, rollout bool) Run {
	t.Helper()
	session, daemon := total*789/800, total*11/800
	if tenTimes {
		session, daemon = 715, 8.2
	}
	duration := 150 * time.Second
	if rollout {
		duration = time.Duration(replicas) * 120 * time.Second
		if explicitlySet("catchupload.rollout-steps") && *rolloutStepsFlag > 0 {
			duration = time.Duration(*rolloutStepsFlag) * 120 * time.Second
		}
	}
	return FromFlags(Run{Name: t.Name(), Replicas: replicas, Offers: []Offer{
		{Kind: "session", PerSecond: session, Contexts: 21450},
		{Kind: "daemon", PerSecond: daemon, Contexts: 1},
	}, Duration: duration, WarmUp: 5 * time.Second, Rollout: rollout})
}

func checkStoredRun(t *testing.T, load *Load, tenTimes, floor bool) {
	t.Helper()
	if err := load.Report.CheckAccounting(); err != nil {
		t.Error(err)
	}
	if err := load.Report.CheckPages(); err != nil {
		t.Error(err)
	}
	if load.Report.Parameters.Rollout {
		if err := load.Report.CheckRollout(); err != nil {
			t.Error(err)
		}
	}
	if load.Report.Latency.P99Seconds > 30 {
		t.Errorf("stored-read p99 %.6fs exceeds 30s", load.Report.Latency.P99Seconds)
	}
	if explicitlySet("catchupload.rate") && *rateFlag < 800 {
		return
	}
	if err := load.Report.CheckAdmission(tenTimes, floor); err != nil {
		t.Error(err)
	}
}

func TestCatchupLoadMixed(t *testing.T) {
	run := storedRun(t, 12, 1200, false, false)
	run.Producers = 300
	load := Start(t, run, artifactDir(t))
	checkStoredRun(t, load, false, true)
}

func TestCatchupLoadTenTimes(t *testing.T) {
	load := Start(t, storedRun(t, 12, 723.2, true, false), artifactDir(t))
	checkStoredRun(t, load, true, false)
}

func TestCatchupLoadTenTimesRollout(t *testing.T) {
	load := Start(t, storedRun(t, 12, 723.2, true, true), artifactDir(t))
	checkStoredRun(t, load, true, false)
}

func TestCatchupLoadRollout(t *testing.T) {
	load := Start(t, storedRun(t, 12, 1200, false, true), artifactDir(t))
	checkStoredRun(t, load, false, false)
}

func TestCatchupLoadThreeReplicas(t *testing.T) {
	for _, single := range []bool{false, true} {
		name := "double"
		if single {
			name = "single"
		}
		t.Run(name, func(t *testing.T) {
			run := storedRun(t, 3, 1200, false, false)
			load := newLoad(t, run, options{singlePage: single})
			load.execute(t, artifactDir(t))
			checkStoredRun(t, load, false, false)
		})
	}
}
