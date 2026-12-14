//go:build multiprocess

package main

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// stallGapApp is the application_name of the self-test's stand-in for the concurrent
	// statement: a session that holds the ShareUpdateExclusiveLock on maintenance_probe_source
	// both monitors read as the build's.
	stallGapApp = "sample-gap-self-test"
	// injectedStall is how long each case stalls a monitor, and stallHeld how much of it the
	// record's part must hold.
	injectedStall = 300 * time.Millisecond
	stallHeld     = 250 * time.Millisecond
	// stallSettle is how long the monitors sample before and after a stall.
	stallSettle = 300 * time.Millisecond
	// cpuBurn is how long the busy processes run.
	cpuBurn = 1500 * time.Millisecond
	// raceGapCause and mixedCoverageCause are the unjudged parts a gap leaves in the race's and the
	// mixed-key monitor's verdicts.
	raceGapCause       = "two samples were more than 100 ms apart"
	mixedCoverageCause = "the mixed-key monitor did not cover the unrelated statement with successful samples at most 100 ms apart"
)

// The race and mixed-key monitors sample a database of the test's own while a stand-in holds the
// concurrent statement, and each case stalls them once: a wait before a send, a sleep in the
// server's statement, a lock the race query waits behind, and busy processes that use up the
// cgroup's CPU quota. The gap's record holds each stall in its own part, and the monitor's verdict
// leaves the run UNKNOWN for that gap; a run with no stall has no record and no gap.
func TestEachInjectedStallLandsInItsPartOfTheGapRecord(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (its run with no stall keeps samples at most raceSampleBound apart), and its busy processes use up the CPU quota of the cgroup those tests share.
	dsn := storetest.URL(t)
	db := connectToBroker(t, dsn)
	if _, err := db.Exec(testwait.Context(t), `create table maintenance_probe_source (id int)`); err != nil {
		t.Fatalf("create the stand-in's table: %v", err)
	}
	serverPart := func(s *gapSplit) float64 { return orZero(s.ServerMS) }
	t.Run("no stall", func(t *testing.T) {
		race, mixed := watchStalls(t, dsn, db, func(*testing.T, *raceMonitor, *unrelatedMonitor) {})
		for name, gaps := range map[string]sampleGaps{"race": race.GapsOverBound.sampleGaps, "mixed-key": mixed.GapsOverBound.sampleGaps} {
			if len(gaps.Records) != 0 || gaps.Unkept != 0 || gaps.Open != nil {
				t.Errorf("the %s monitor recorded gaps with no stall: %s", name, fieldsOf(map[string]any{"gaps": gaps}))
			}
		}
		if unknown := (raceResult{locks: race}).samplingGaps(); len(unknown) != 0 {
			t.Errorf("the race monitor's samples with no stall leave %q unjudged", unknown)
		}
		if _, unknown := mixed.causes(raceResult{}, unrelatedBoot{}); slices.Contains(unknown, mixedCoverageCause) {
			t.Errorf("the mixed-key monitor's samples with no stall leave its coverage unjudged")
		}
		for name, last := range map[string]sampleClock{"race": race.GapsOverBound.last, "mixed-key": mixed.GapsOverBound.last} {
			bind := last.statementStart.Sub(last.bound)
			t.Logf("the %s monitor's last sample spent %s from its Bind's arrival to its Execute", name, bind)
			if last.bound.IsZero() || bind >= 5*time.Millisecond {
				t.Errorf("the %s monitor's last sample, behind no lock, spent %s from its Bind's arrival to its Execute; want under 5 ms", name, bind)
			}
		}
	})
	t.Run("a wait before the send", func(t *testing.T) {
		race, mixed := watchStalls(t, dsn, db, func(t *testing.T, race *raceMonitor, mixed *unrelatedMonitor) {
			injectBoth(t, race, mixed, sampleInjection{delay: injectedStall})
		})
		requireStallIn(t, "tick to send", race, mixed, func(s *gapSplit) float64 { return s.TickToSendMS })
	})
	t.Run("a sleep in the server's statement", func(t *testing.T) {
		race, mixed := watchStalls(t, dsn, db, func(t *testing.T, race *raceMonitor, mixed *unrelatedMonitor) {
			injectBoth(t, race, mixed, sampleInjection{serverSleep: injectedStall})
		})
		requireStallIn(t, "the server's time", race, mixed, serverPart)
	})
	t.Run("a lock the race query waits behind", func(t *testing.T) {
		closed := startClosedMonitor(t, dsn, stallGapApp)
		locker := connectToBroker(t, dsn)
		var locked, released time.Time
		race, mixed := watchStalls(t, dsn, db, func(t *testing.T, _ *raceMonitor, _ *unrelatedMonitor) {
			ctx := testwait.Context(t)
			tx, err := locker.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the lock's transaction: %v", err)
			}
			if _, err := tx.Exec(ctx, `lock table broker_schema_migrations in access exclusive mode`); err != nil {
				t.Fatalf("lock broker_schema_migrations: %v", err)
			}
			locked = time.Now()
			testwait.Span(t, injectedStall, "the race query waits behind the lock for as long as the test holds it, and no state the test reads ends that wait sooner")
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("release broker_schema_migrations: %v", err)
			}
			released = time.Now()
		})
		samples := closed.finish(t)
		overlaps := func(r sampleGap) bool { return r.Start.Before(released) && r.End.After(locked) }
		r, ok := recordWith(race.GapsOverBound.sampleGaps, serverPart)
		switch {
		case !ok || !overlaps(r):
			t.Errorf("no race record over the lock, %s..%s, holds %s in the server's time: %s", locked.Format(time.RFC3339Nano), released.Format(time.RFC3339Nano), stallHeld, fieldsOf(map[string]any{"gaps": race.GapsOverBound}))
		case orZero(r.Split.BindToStatementMS) < milliseconds(stallHeld) || orZero(r.Split.SendToServerMS) >= 50:
			// The Bind waits for the plan's lock before the Execute sets statement_timestamp(), and the
			// way to the server stays short: the wait is the server's, not the network's or the driver's.
			t.Errorf("the race record over the lock splits as %s; want the wait from the Bind's arrival to the Execute and under 50 ms to the server", fieldsOf(map[string]any{"split": r.Split}))
		}
		if !slices.Contains((raceResult{locks: race}).samplingGaps(), raceGapCause) {
			t.Errorf("the race monitor's verdict leaves no gap unjudged behind the lock")
		}
		if slices.ContainsFunc(mixed.GapsOverBound.Records, overlaps) {
			t.Errorf("the mixed-key monitor, whose query reads no table, recorded a gap over the lock: %s", fieldsOf(map[string]any{"gaps": mixed.GapsOverBound}))
		}
		if gaps, unjudged := closedGapRecords(samples, locked, released), closedSampleGaps(samples, locked, released); len(gaps.Records) != 0 || gaps.Open != nil || len(unjudged) != 0 {
			t.Errorf("the closed-set monitor, whose query reads no table, recorded %s and judged %q over the lock", fieldsOf(map[string]any{"gaps": gaps}), unjudged)
		}
	})
	t.Run("busy processes that use up the CPU quota", func(t *testing.T) {
		busy, why := busyProcessesOverQuota()
		if why != "" {
			t.Skip(why)
		}
		var from, to time.Time
		race, mixed := watchStalls(t, dsn, db, func(t *testing.T, _ *raceMonitor, _ *unrelatedMonitor) {
			from = time.Now()
			burnCPU(t, busy)
			to = time.Now()
		})
		throttled := func(r sampleGap) bool {
			return r.Start.Before(to) && r.End.After(from) && r.Driver != nil &&
				r.Driver.Deltas["cpu.stat nr_throttled"] > 0 && r.Driver.Deltas["cpu.stat throttled_usec"] > 0
		}
		raceThrottled, mixedThrottled := slices.ContainsFunc(race.GapsOverBound.Records, throttled), slices.ContainsFunc(mixed.GapsOverBound.Records, throttled)
		if !raceThrottled && !mixedThrottled {
			t.Errorf("no gap over the bound during %d busy processes shows nr_throttled and throttled_usec rising: race %s, mixed-key %s", busy, fieldsOf(map[string]any{"gaps": race.GapsOverBound}), fieldsOf(map[string]any{"gaps": mixed.GapsOverBound}))
		}
		if raceThrottled && !slices.Contains((raceResult{locks: race}).samplingGaps(), raceGapCause) {
			t.Errorf("the race monitor's throttled gap leaves no gap unjudged in its verdict")
		}
		if _, unknown := mixed.causes(raceResult{}, unrelatedBoot{}); mixedThrottled && !slices.Contains(unknown, mixedCoverageCause) {
			t.Errorf("the mixed-key monitor's throttled gap leaves its coverage judged")
		}
	})
}

// watchStalls runs the race and mixed-key monitors on dsn's database through stall, from
// stallSettle before it to stallSettle after it, beside a stand-in that holds the concurrent
// statement until then, and answers what each saw once a last sample has seen the statement end.
func watchStalls(t *testing.T, dsn string, db *pgx.Conn, stall func(*testing.T, *raceMonitor, *unrelatedMonitor)) (raceLocks, unrelatedLocks) {
	t.Helper()
	ctx := testwait.Context(t)
	holder := connectToBroker(t, runnerDSN(t, dsn, stallGapApp))
	statement, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the stand-in statement: %v", err)
	}
	if _, err := statement.Exec(ctx, `lock table maintenance_probe_source in share update exclusive mode`); err != nil {
		t.Fatalf("hold the stand-in statement's lock: %v", err)
	}
	raceConn, mixedConn := connectToBroker(t, dsn), connectToBroker(t, dsn)
	own := []int32{int32(db.PgConn().PID()), int32(raceConn.PgConn().PID()), int32(mixedConn.PgConn().PID())}
	race := startRaceMonitor(t, raceConn, stallGapApp, own)
	ended := make(chan struct{})
	race.follow(ended)
	mixed := startUnrelatedMonitor(t, mixedConn, stallGapApp, race.exited)
	const settled = "the monitors sample at their own period whatever the test does, and a stall's gap needs samples on both sides of it"
	testwait.Span(t, stallSettle, settled)
	stall(t, race, mixed)
	testwait.Span(t, stallSettle, settled)
	if err := statement.Commit(ctx); err != nil {
		t.Fatalf("end the stand-in statement: %v", err)
	}
	close(ended)
	raced := testwait.Receive(t, "the race monitor's last sample", race.done)
	mixedSeen := testwait.Receive(t, "the mixed-key monitor's last sample", mixed.done)
	t.Logf("race monitor: %s", fieldsOf(map[string]any{"max_sample_gap_ms": raced.MaxGapMS, "samples": raced.Samples, "gaps_over_bound": raced.GapsOverBound}))
	t.Logf("mixed-key monitor: %s", fieldsOf(map[string]any{"max_sample_gap_ms": mixedSeen.MaxGapMS, "samples": mixedSeen.Samples, "gaps_over_bound": mixedSeen.GapsOverBound}))
	return raced, mixedSeen
}

// injectBoth hands stall to each monitor's next sample, which its loop takes within a sample
// period, and returns once the stall has played out.
func injectBoth(t *testing.T, race *raceMonitor, mixed *unrelatedMonitor, stall sampleInjection) {
	t.Helper()
	for _, to := range []chan<- sampleInjection{race.inject, mixed.inject} {
		select {
		case to <- stall:
		case <-time.After(time.Second):
			t.Fatalf("a monitor took no stall within a second")
		}
	}
	testwait.Span(t, injectedStall, "the stall plays out in the monitors' own goroutines, and no state the test reads says when it is over")
}

// orZero is a part a split may lack, 0 where it does.
func orZero(part *float64) float64 {
	if part == nil {
		return 0
	}
	return *part
}

// recordWith is the first of gaps' records with a known split whose part holds at least stallHeld.
func recordWith(gaps sampleGaps, part func(*gapSplit) float64) (sampleGap, bool) {
	for _, r := range gaps.Records {
		if r.Split != nil && r.Split.Known && part(r.Split) >= milliseconds(stallHeld) {
			return r, true
		}
	}
	return sampleGap{}, false
}

// requireStallIn requires a record of each monitor whose part, named name, holds the stall, and
// each monitor's verdict to leave that gap unjudged.
func requireStallIn(t *testing.T, name string, race raceLocks, mixed unrelatedLocks, part func(*gapSplit) float64) {
	t.Helper()
	if _, ok := recordWith(race.GapsOverBound.sampleGaps, part); !ok {
		t.Errorf("no race record holds %s in %s: %s", stallHeld, name, fieldsOf(map[string]any{"gaps": race.GapsOverBound}))
	}
	if _, ok := recordWith(mixed.GapsOverBound.sampleGaps, part); !ok {
		t.Errorf("no mixed-key record holds %s in %s: %s", stallHeld, name, fieldsOf(map[string]any{"gaps": mixed.GapsOverBound}))
	}
	if !slices.Contains((raceResult{locks: race}).samplingGaps(), raceGapCause) {
		t.Errorf("the race monitor's verdict leaves the stall's gap judged")
	}
	if _, unknown := mixed.causes(raceResult{}, unrelatedBoot{}); !slices.Contains(unknown, mixedCoverageCause) {
		t.Errorf("the mixed-key monitor's verdict leaves the stall's gap judged")
	}
}

// busyProcessesOverQuota is how many busy processes use up the test cgroup's CPU quota, or why
// none can: a cgroup with no quota, or one whose quota is no less than the CPUs its processes run
// on.
func busyProcessesOverQuota() (int, string) {
	raw, err := os.ReadFile(cgroupDir + "/cpu.max")
	if err != nil {
		return 0, fmt.Sprintf("the test's cgroup has no CPU quota for busy processes to use up: %v", err)
	}
	quota, period, _ := strings.Cut(strings.TrimSpace(string(raw)), " ")
	if quota == "max" {
		return 0, fmt.Sprintf("the test's cgroup has no CPU quota for busy processes to use up: cpu.max is %q", strings.TrimSpace(string(raw)))
	}
	q, quotaErr := strconv.ParseFloat(quota, 64)
	p, periodErr := strconv.ParseFloat(period, 64)
	if quotaErr != nil || periodErr != nil || p <= 0 {
		return 0, fmt.Sprintf("cpu.max %q is not a quota and a period", strings.TrimSpace(string(raw)))
	}
	cpus := q / p
	if cpus >= float64(runtime.NumCPU()) {
		return 0, fmt.Sprintf("the cgroup's quota of %.2f CPUs is no less than the %d CPUs its processes run on, so busy processes cannot use it up", cpus, runtime.NumCPU())
	}
	return runtime.NumCPU() + int(math.Ceil(cpus)), ""
}

// burnCPU runs n busy processes for cpuBurn and ends them.
func burnCPU(t *testing.T, n int) {
	t.Helper()
	busy := make([]*exec.Cmd, 0, n)
	stop := func() {
		for _, cmd := range busy {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		busy = nil
	}
	t.Cleanup(stop)
	for range n {
		cmd := exec.Command("sh", "-c", "while :; do :; done")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start a busy process: %v", err)
		}
		busy = append(busy, cmd)
	}
	testwait.Span(t, cpuBurn, "the busy processes use up the quota for as long as they run, and the test reads no state that says the monitors were throttled before the records do")
	stop()
}
