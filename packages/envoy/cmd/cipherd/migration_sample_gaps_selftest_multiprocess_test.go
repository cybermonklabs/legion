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
	// cpuBurnAround is how long the busy processes run before the injected wait and after it.
	cpuBurnAround = 600 * time.Millisecond
	// requireCPUQuotaEnv, set to 1, makes the CPU case fail where it cannot run, not skip: the
	// route.sh that runs the proof's Job sets it, since that proof needs the case.
	requireCPUQuotaEnv = "AUDIT_SAMPLE_GAP_REQUIRE_CPU_QUOTA"
	// raceGapCause and mixedCoverageCause are the unjudged parts a gap leaves in the race's and the
	// mixed-key monitor's verdicts.
	raceGapCause       = "two samples were more than 100 ms apart"
	mixedCoverageCause = "the mixed-key monitor did not cover the unrelated statement with successful samples at most 100 ms apart"
)

// The race and mixed-key monitors sample a database of the test's own while a stand-in holds the
// concurrent statement, and each case stalls them once: a wait before a send, a sleep in the
// server's statement, a lock the race query waits behind, and a wait before a send while busy
// processes use up the cgroup's CPU quota. The record of the gap over each stall holds the stall in
// its own part, and the monitor's verdict leaves the run UNKNOWN for that gap; a run with no stall
// has no record and no gap. The wait's record shows the test container's cpu.stat unthrottled
// where it can be read, and the same wait's record among the busy processes shows it throttled.
func TestEachInjectedStallLandsInItsPartOfTheGapRecord(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (its run with no stall keeps samples at most raceSampleBound apart), and its busy processes use up the CPU quota of the cgroup those tests share.
	dsn := storetest.URL(t)
	db := connectToBroker(t, dsn)
	if _, err := db.Exec(testwait.Context(t), `create table maintenance_probe_source (id int)`); err != nil {
		t.Fatalf("create the stand-in's table: %v", err)
	}
	serverPart := func(s *gapSplit) float64 { return orZero(s.ServerMS) }
	tickToSend := func(s *gapSplit) float64 { return s.TickToSendMS }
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
		var stall stallWindow
		race, mixed := watchStalls(t, dsn, db, func(t *testing.T, race *raceMonitor, mixed *unrelatedMonitor) {
			stall = injectBoth(t, race, mixed, sampleInjection{delay: injectedStall})
		})
		records := requireStallIn(t, "tick to send", stall, race, mixed, tickToSend)
		// The control for the busy processes' case: with none running, the quota throttles nothing.
		if _, err := os.ReadFile(cgroupDir + "/cpu.stat"); err == nil {
			for monitor, r := range records {
				if !unthrottledIn(r) {
					t.Errorf("the %s record of a wait with no busy processes shows the test container's counters %s; want cpu.stat nr_throttled and throttled_usec read and unchanged", monitor, fieldsOf(map[string]any{"driver_counters": r.Driver}))
				}
			}
		}
	})
	t.Run("a sleep in the server's statement", func(t *testing.T) {
		var stall stallWindow
		race, mixed := watchStalls(t, dsn, db, func(t *testing.T, race *raceMonitor, mixed *unrelatedMonitor) {
			stall = injectBoth(t, race, mixed, sampleInjection{serverSleep: injectedStall})
		})
		requireStallIn(t, "the server's time", stall, race, mixed, serverPart)
	})
	t.Run("a lock the race query waits behind", func(t *testing.T) {
		closed := startClosedMonitor(t, dsn, stallGapApp)
		locker := connectToBroker(t, dsn)
		var stall stallWindow
		race, mixed := watchStalls(t, dsn, db, func(t *testing.T, _ *raceMonitor, _ *unrelatedMonitor) {
			ctx := testwait.Context(t)
			tx, err := locker.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the lock's transaction: %v", err)
			}
			if _, err := tx.Exec(ctx, `lock table broker_schema_migrations in access exclusive mode`); err != nil {
				t.Fatalf("lock broker_schema_migrations: %v", err)
			}
			stall.from = time.Now()
			testwait.Span(t, injectedStall, "the race query waits behind the lock for as long as the test holds it, and no state the test reads ends that wait sooner")
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("release broker_schema_migrations: %v", err)
			}
			stall.to = time.Now()
		})
		samples := closed.finish(t)
		r, ok := recordWith(race.GapsOverBound.sampleGaps, serverPart, stall)
		switch {
		case !ok:
			t.Errorf("no race record over the lock, %s, holds %s in the server's time: %s", stall, stallHeld, fieldsOf(map[string]any{"gaps": race.GapsOverBound}))
		case orZero(r.Split.BindToStatementMS) < milliseconds(stallHeld) || orZero(r.Split.SendToServerMS) >= 50:
			// The Bind waits for the plan's lock before the Execute sets statement_timestamp(), and the
			// way to the server stays short: the wait is the server's, not the network's or the driver's.
			t.Errorf("the race record over the lock splits as %s; want the wait from the Bind's arrival to the Execute and under 50 ms to the server", fieldsOf(map[string]any{"split": r.Split}))
		}
		if !slices.Contains((raceResult{locks: race}).samplingGaps(), raceGapCause) {
			t.Errorf("the race monitor's verdict leaves no gap unjudged behind the lock")
		}
		if slices.ContainsFunc(mixed.GapsOverBound.Records, stall.overlaps) {
			t.Errorf("the mixed-key monitor, whose query reads no table, recorded a gap over the lock: %s", fieldsOf(map[string]any{"gaps": mixed.GapsOverBound}))
		}
		if gaps, unjudged := closedGapRecords(samples, stall.from, stall.to), closedSampleGaps(samples, stall.from, stall.to); len(gaps.Records) != 0 || gaps.Open != nil || len(unjudged) != 0 {
			t.Errorf("the closed-set monitor, whose query reads no table, recorded %s and judged %q over the lock", fieldsOf(map[string]any{"gaps": gaps}), unjudged)
		}
	})
	t.Run("busy processes that use up the CPU quota", func(t *testing.T) {
		busy, why := busyProcessesOverQuota()
		switch skip, fail := withoutQuota(why, os.Getenv(requireCPUQuotaEnv)); {
		case fail:
			t.Fatal(why)
		case skip:
			t.Skip(why)
		}
		// On the proof's Job class (a 4-CPU quota over a 100 ms CFS period, 8 CPUs visible), 12
		// busy processes alone left the largest gap at 64-65 ms: a throttled cgroup ran again within
		// the period. That one measured configuration says nothing of others, so the injected wait
		// makes the gap, and its record shows whether the throttling fell inside it.
		var stall stallWindow
		var burned counterDeltas
		race, mixed := watchStalls(t, dsn, db, func(t *testing.T, race *raceMonitor, mixed *unrelatedMonitor) {
			burned = burnCPU(t, busy, func() { stall = injectBoth(t, race, mixed, sampleInjection{delay: injectedStall}) })
		})
		t.Logf("through %d busy processes and the injected wait, the race monitor's largest gap was %v ms with %d intervals over 50 ms, and the mixed-key monitor's %v ms with %d", busy, race.MaxGapMS, race.GapsOverBound.NearMisses, mixed.MaxGapMS, mixed.GapsOverBound.NearMisses)
		if burned.Deltas["cpu.stat throttled_usec"] == 0 {
			t.Errorf("the test container's cpu.stat throttled_usec did not rise over %d busy processes, so they did not use up the quota: %s", busy, fieldsOf(map[string]any{"counters": burned}))
		}
		for monitor, r := range requireStallIn(t, "tick to send", stall, race, mixed, tickToSend) {
			if !throttledIn(r) {
				t.Errorf("the %s record of the wait among %d busy processes shows the test container's counters %s; want cpu.stat nr_throttled and throttled_usec risen", monitor, busy, fieldsOf(map[string]any{"driver_counters": r.Driver}))
			}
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

// stallWindow is when a case stalled the monitors, from just before the stall began to just after
// it ended.
type stallWindow struct{ from, to time.Time }

// overlaps reports whether r's gap, from its Start to its End, overlaps w.
func (w stallWindow) overlaps(r sampleGap) bool { return r.Start.Before(w.to) && r.End.After(w.from) }

func (w stallWindow) String() string {
	return w.from.Format(time.RFC3339Nano) + ".." + w.to.Format(time.RFC3339Nano)
}

// injectBoth hands stall to each monitor's next sample, which its loop takes within a sample
// period, and returns once the stall has played out, with when it ran.
func injectBoth(t *testing.T, race *raceMonitor, mixed *unrelatedMonitor, stall sampleInjection) stallWindow {
	t.Helper()
	w := stallWindow{from: time.Now()}
	for _, to := range []chan<- sampleInjection{race.inject, mixed.inject} {
		select {
		case to <- stall:
		case <-time.After(time.Second):
			t.Fatalf("a monitor took no stall within a second")
		}
	}
	testwait.Span(t, injectedStall, "the stall plays out in the monitors' own goroutines, and no state the test reads says when it is over")
	w.to = time.Now()
	return w
}

// orZero is a part a split may lack, 0 where it does.
func orZero(part *float64) float64 {
	if part == nil {
		return 0
	}
	return *part
}

// recordWith is the first of gaps' records that overlaps stall and has a known split whose part
// holds at least stallHeld: a record outside stall is another gap's, however long.
func recordWith(gaps sampleGaps, part func(*gapSplit) float64, stall stallWindow) (sampleGap, bool) {
	for _, r := range gaps.Records {
		if stall.overlaps(r) && r.Split != nil && r.Split.Known && part(r.Split) >= milliseconds(stallHeld) {
			return r, true
		}
	}
	return sampleGap{}, false
}

// requireStallIn requires a record of each monitor over stall whose part, named name, holds the
// stall, and each monitor's verdict to leave that gap unjudged. It answers the records it found,
// by monitor.
func requireStallIn(t *testing.T, name string, stall stallWindow, race raceLocks, mixed unrelatedLocks, part func(*gapSplit) float64) map[string]sampleGap {
	t.Helper()
	found := map[string]sampleGap{}
	for monitor, gaps := range map[string]answeredGaps{"race": race.GapsOverBound, "mixed-key": mixed.GapsOverBound} {
		r, ok := recordWith(gaps.sampleGaps, part, stall)
		if !ok {
			t.Errorf("no %s record over the stall, %s, holds %s in %s: %s", monitor, stall, stallHeld, name, fieldsOf(map[string]any{"gaps": gaps}))
			continue
		}
		found[monitor] = r
	}
	if !slices.Contains((raceResult{locks: race}).samplingGaps(), raceGapCause) {
		t.Errorf("the race monitor's verdict leaves the stall's gap judged")
	}
	if _, unknown := mixed.causes(raceResult{}, unrelatedBoot{}); !slices.Contains(unknown, mixedCoverageCause) {
		t.Errorf("the mixed-key monitor's verdict leaves the stall's gap judged")
	}
	return found
}

// throttledIn reports whether the test container's cpu.stat nr_throttled and throttled_usec both
// rose over r.
func throttledIn(r sampleGap) bool {
	return r.Driver != nil && r.Driver.Deltas["cpu.stat nr_throttled"] > 0 && r.Driver.Deltas["cpu.stat throttled_usec"] > 0
}

// unthrottledIn reports whether the test container's cpu.stat nr_throttled and throttled_usec were
// both read at r's two ends and neither rose.
func unthrottledIn(r sampleGap) bool {
	if r.Driver == nil {
		return false
	}
	periods, periodsRead := r.Driver.Deltas["cpu.stat nr_throttled"]
	usec, usecRead := r.Driver.Deltas["cpu.stat throttled_usec"]
	return periodsRead && usecRead && periods == 0 && usec == 0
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

// withoutQuota is how the CPU case meets busyProcessesOverQuota's reason why, under setting,
// requireCPUQuotaEnv's value: it runs where there is no reason, fails where setting is 1, and skips
// elsewhere.
func withoutQuota(why, setting string) (skip, fail bool) {
	if why == "" {
		return false, false
	}
	return setting != "1", setting == "1"
}

// burnCPU runs n busy processes from cpuBurnAround before during to cpuBurnAround after it, and
// answers how the test container's cgroup counters rose from just before the first started to just
// after the last ended.
func burnCPU(t *testing.T, n int, during func()) counterDeltas {
	t.Helper()
	stalls := newDriverStalls(cgroupDir)
	var before, after driverReading
	busy := make([]*exec.Cmd, 0, n)
	stop := func() {
		for _, cmd := range busy {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		busy = nil
	}
	t.Cleanup(stop)
	stalls.read(&before)
	for range n {
		cmd := exec.Command("sh", "-c", "while :; do :; done")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start a busy process: %v", err)
		}
		busy = append(busy, cmd)
	}
	testwait.Span(t, cpuBurnAround, "the injected wait starts once the busy processes have used up the quota for some CFS periods, and the samples the monitors take meanwhile, which no state the test reads ends sooner, show the busy processes alone")
	during()
	testwait.Span(t, cpuBurnAround, "the busy processes run on past the injected wait so that the readings that close its gap come while they still run, and no state the test reads says those readings are done")
	stop()
	stalls.read(&after)
	return before.cgroup.deltas(after.cgroup)
}

// A stall's record overlaps the stall and holds stallHeld in its part: a record that holds as much
// but ends by the stall's start or starts at its end is another gap's, so the stall's own record is
// found after it.
func TestAStallsRecordOverlapsTheStall(t *testing.T) {
	t.Parallel()
	at := time.Unix(5000, 0)
	ms := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	record := func(start, end int, tick time.Duration) sampleGap {
		return sampleGap{Start: ms(start), End: ms(end), Milliseconds: float64(end - start), Split: &gapSplit{TickToSendMS: milliseconds(tick), Known: true}}
	}
	tickToSend := func(s *gapSplit) float64 { return s.TickToSendMS }
	stall := stallWindow{from: ms(1000), to: ms(1300)}
	for _, c := range []struct {
		name    string
		records []sampleGap
		want    int
	}{
		{"one before the stall", []sampleGap{record(0, 320, injectedStall)}, -1},
		{"one that ends at the stall's start", []sampleGap{record(680, 1000, injectedStall)}, -1},
		{"one that starts at the stall's end", []sampleGap{record(1300, 1620, injectedStall)}, -1},
		{"one after the stall", []sampleGap{record(2000, 2320, injectedStall)}, -1},
		{"one over the stall's start", []sampleGap{record(990, 1310, injectedStall)}, 0},
		{"one inside the stall", []sampleGap{record(1010, 1290, stallHeld)}, 0},
		{"one over the stall short of stallHeld", []sampleGap{record(990, 1310, stallHeld-time.Millisecond)}, -1},
		{"one before the stall, then the stall's", []sampleGap{record(0, 320, injectedStall), record(990, 1310, injectedStall)}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := recordWith(sampleGaps{Records: c.records}, tickToSend, stall)
			switch {
			case c.want < 0 && ok:
				t.Errorf("found %+v for the stall %s; want none", got, stall)
			case c.want >= 0 && (!ok || !got.Start.Equal(c.records[c.want].Start)):
				t.Errorf("found %+v (found %v) for the stall %s; want %+v", got, ok, stall, c.records[c.want])
			}
		})
	}
}

// The CPU case runs on a quota busy processes can use up. Without one it fails where
// requireCPUQuotaEnv is 1, as on the proof's route, and skips elsewhere.
func TestTheCPUCaseFailsWithoutAQuotaOnlyWhereOneIsRequired(t *testing.T) {
	t.Parallel()
	const why = "the test's cgroup has no CPU quota for busy processes to use up: cpu.max is \"max 100000\""
	for _, c := range []struct {
		why, setting string
		skip, fail   bool
	}{
		{"", "", false, false},
		{"", "1", false, false},
		{why, "", true, false},
		{why, "0", true, false},
		{why, "1", false, true},
	} {
		if skip, fail := withoutQuota(c.why, c.setting); skip != c.skip || fail != c.fail {
			t.Errorf("withoutQuota(%q, %q) = skip %v, fail %v; want skip %v, fail %v", c.why, c.setting, skip, fail, c.skip, c.fail)
		}
	}
}

// A stall's record shows the quota's throttling only where cpu.stat nr_throttled and
// throttled_usec both rose over it, and shows none only where both were read at its two ends and
// neither rose. A counter read at one end only is missing, never a 0.
func TestAStallRecordShowsThrottlingFromBothCPUStatCounters(t *testing.T) {
	t.Parallel()
	with := func(deltas map[string]uint64, missing map[string]string) sampleGap {
		return sampleGap{Driver: &driverDeltas{counterDeltas: counterDeltas{Deltas: deltas, Missing: missing}}}
	}
	unread := map[string]string{"cpu.stat nr_throttled": "open /sys/fs/cgroup/cpu.stat: no such file or directory", "cpu.stat throttled_usec": "open /sys/fs/cgroup/cpu.stat: no such file or directory"}
	for _, c := range []struct {
		name                   string
		r                      sampleGap
		throttled, unthrottled bool
	}{
		{"both risen", with(map[string]uint64{"cpu.stat nr_throttled": 3, "cpu.stat throttled_usec": 41000}, nil), true, false},
		{"both read and unchanged", with(map[string]uint64{"cpu.stat nr_throttled": 0, "cpu.stat throttled_usec": 0}, nil), false, true},
		{"only nr_throttled risen", with(map[string]uint64{"cpu.stat nr_throttled": 1, "cpu.stat throttled_usec": 0}, nil), false, false},
		{"only throttled_usec risen", with(map[string]uint64{"cpu.stat nr_throttled": 0, "cpu.stat throttled_usec": 900}, nil), false, false},
		{"throttled_usec unread", with(map[string]uint64{"cpu.stat nr_throttled": 0}, map[string]string{"cpu.stat throttled_usec": errNoReading.Error()}), false, false},
		{"cpu.stat unread", with(nil, unread), false, false},
		{"no driver counters", sampleGap{}, false, false},
	} {
		if throttled, unthrottled := throttledIn(c.r), unthrottledIn(c.r); throttled != c.throttled || unthrottled != c.unthrottled {
			t.Errorf("%s: throttled %v, unthrottled %v; want %v and %v", c.name, throttled, unthrottled, c.throttled, c.unthrottled)
		}
	}
}
