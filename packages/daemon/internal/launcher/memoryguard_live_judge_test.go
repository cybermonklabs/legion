//go:build linux

package launcher

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	liveJudgeLimit = 6400 * guardMiB
	liveJudgeAct   = 85
)

var liveJudgeStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

// TestTheControllerLiveTestReadsTheLinesTheControllersGuardWrites feeds the live test's line reader
// the started, ended and off lines that the controller pod's guard writes in the fake pod.
func TestTheControllerLiveTestReadsTheLinesTheControllersGuardWrites(t *testing.T) {
	t.Parallel()
	r := &controllerLiveRun{}
	lines := &controllerLiveLines{out: &controllerLiveLog{}, name: "stderr", onLine: r.noteLine}
	state := func() (started bool, off string, ended map[int]controllerLiveEnded) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.guardStarted, r.guardOff, maps.Clone(r.ended)
	}
	sizes := map[int]uint64{ctlOmp: 2 * guardGiB, ctlEval: 900 * guardMiB, ctlKernel: 700 * guardMiB, ctlCommand: 500 * guardMiB}
	var firstEval controllerLiveEnded
	if !t.Run("two kills", func(t *testing.T) {
		pod := controllerTree(t, sizes)
		rig := useGuardPod(t, pod, nil)
		reported := liveJudgeReported(t)
		m, log := controllerManager()
		m.stderr = io.MultiWriter(log, lines)
		serveControllerGuard(t, m, &pidGuard{})
		rig.started()
		for _, step := range []struct {
			reading uint64
			want    []int
		}{
			{3400 * guardMiB, nil},
			{guardHigh, []int{ctlEval}},
			{3550 * guardMiB, []int{ctlEval, ctlKernel}},
		} {
			pod.setAnon(step.reading)
			rig.tick()
			if kills := rig.signal.kills(); !slices.Equal(kills, step.want) {
				t.Fatalf("at a reading of %d MiB the guard killed %v, want %v; its log:\n%s", step.reading>>20, kills, step.want, rig.log())
			}
		}
		kills, ended := reported(), guardLines(log, "ended ")
		if len(kills) != 2 || len(ended) != 2 {
			t.Fatalf("the guard reported %d kills and wrote %d ended lines, want 2 of each; its log:\n%s", len(kills), len(ended), log.String())
		}
		if kills[0].ReadingBytes != guardHigh || kills[1].ReadingBytes != 3550*guardMiB {
			t.Fatalf("the kills came at the readings %d and %d, want %d and %d", kills[0].ReadingBytes, kills[1].ReadingBytes, guardHigh, 3550*guardMiB)
		}
		want := map[int]controllerLiveEnded{}
		for i, k := range kills {
			if k.Rule == "" || k.Sizes == "" || k.WarmUp == "" || k.First == "" {
				t.Fatalf("kill %d is %+v: its line shows a dash for an empty rule, sizes, warm_up or first, want each set", i+1, k)
			}
			w := controllerLiveEnded{rule: k.Rule, sizes: k.Sizes, warmUp: k.WarmUp, first: k.First, reading: k.ReadingBytes}
			if pid, got, ok := controllerLiveEndedOf(ended[i]); !ok || pid != k.PID || got != w {
				t.Errorf("the ended line %q reads as pid=%d %+v ok=%t, want pid=%d %+v ok=true", ended[i], pid, got, ok, k.PID, w)
			}
			want[k.PID] = w
		}
		started, off, seen := state()
		if !started || off != "" || !maps.Equal(seen, want) {
			t.Errorf("after the guard's lines the run holds started=%t off=%q ended=%+v, want started=true, no off line and ended=%+v", started, off, seen, want)
		}
		firstEval = want[ctlEval]

		for _, line := range guardLines(log, "started ") {
			if pid, got, ok := controllerLiveEndedOf(line); ok || pid != 0 {
				t.Errorf("the started line %q reads as an ended line, pid=%d %+v", line, pid, got)
			}
		}
		noPID := strings.Replace(ended[0], fmt.Sprintf("pid=%d ", ctlEval), "", 1)
		if pid, got, ok := controllerLiveEndedOf(noPID); noPID == ended[0] || ok || pid != 0 {
			t.Errorf("the ended line with no pid %q reads as pid=%d %+v ok=%t, want ok=false", noPID, pid, got, ok)
		}
		cut := strings.Index(ended[0], ` executable="`)
		if cut < 0 {
			t.Fatalf("the ended line %q names no executable", ended[0])
		}
		forged := ended[0][:cut] + ` executable="omp pid=1 rule=forged reading=1"`
		if pid, got, ok := controllerLiveEndedOf(forged); !ok || pid != ctlEval || got != want[ctlEval] {
			t.Errorf("the ended line %q reads as pid=%d %+v ok=%t, want the fields before its executable, pid=%d %+v", forged, pid, got, ok, ctlEval, want[ctlEval])
		}
	}) {
		return
	}
	if !t.Run("the same pid ended again", func(t *testing.T) {
		pod := controllerTree(t, sizes)
		rig := useGuardPod(t, pod, nil)
		m, log := controllerManager()
		m.stderr = io.MultiWriter(log, lines)
		serveControllerGuard(t, m, &pidGuard{})
		rig.started()
		pod.setAnon(3700 * guardMiB)
		rig.tick()
		if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlEval}) {
			t.Fatalf("the guard killed %v, want [%d]; its log:\n%s", kills, ctlEval, rig.log())
		}
		ended := guardLines(log, "ended ")
		if len(ended) != 1 {
			t.Fatalf("the guard wrote the ended lines %q, want one", ended)
		}
		if pid, got, ok := controllerLiveEndedOf(ended[0]); !ok || pid != ctlEval || got.reading != 3700*guardMiB {
			t.Fatalf("the second ended line %q reads as pid=%d %+v ok=%t, want pid=%d at a reading of %d", ended[0], pid, got, ok, ctlEval, 3700*guardMiB)
		}
		if _, _, seen := state(); len(seen) != 2 || seen[ctlEval] != firstEval {
			t.Errorf("after a second ended line for pid %d the run holds %+v, want its first, %+v, kept", ctlEval, seen, firstEval)
		}
	}) {
		return
	}
	var firstOff string
	if !t.Run("off: not the container's first process", func(t *testing.T) {
		useContainerInit(t, false)
		m, log := controllerManager()
		m.stderr = io.MultiWriter(log, lines)
		serveControllerGuard(t, m, &pidGuard{})
		off := guardLines(log, "off ")
		if len(off) != 1 {
			t.Fatalf("the launcher wrote the off lines %q, want one", off)
		}
		if pid, got, ok := controllerLiveEndedOf(off[0]); ok || pid != 0 {
			t.Errorf("the off line %q reads as an ended line, pid=%d %+v", off[0], pid, got)
		}
		if _, held, _ := state(); held != off[0] {
			t.Errorf("the run holds the off line %q, want %q", held, off[0])
		}
		firstOff = off[0]
	}) {
		return
	}
	t.Run("off: in a microVM", func(t *testing.T) {
		pod := guestControllerTree(t)
		rig := useGuestPod(t, pod, nil)
		m, log := controllerManager()
		m.stderr = io.MultiWriter(log, lines)
		serveControllerGuardOf(t, Config{MicroVM: true, StopGrace: 5 * time.Second, selfPID: guardSelf}, m, &pidGuard{})
		rig.started()
		off := guardLines(log, "off ")
		if len(off) != 1 || off[0] == firstOff {
			t.Fatalf("the launcher wrote the off lines %q, want one apart from the first, %q", off, firstOff)
		}
		started, held, seen := state()
		if !started || held != firstOff || len(seen) != 2 || seen[ctlEval] != firstEval {
			t.Errorf("after a second off line the run holds started=%t off=%q ended=%+v, want started=true, the first off line %q and the first ended lines",
				started, held, seen, firstOff)
		}
	})
}

func liveJudgeReported(t *testing.T) func() []memoryguard.Kill {
	t.Helper()
	var mu sync.Mutex
	var kills []memoryguard.Kill
	wrapMemoryGuard(t, func(built func(memoryguard.Config) *memoryguard.Guard) func(memoryguard.Config) *memoryguard.Guard {
		return func(cfg memoryguard.Config) *memoryguard.Guard {
			sink := cfg.Sink
			cfg.Sink = func(k memoryguard.Kill) {
				mu.Lock()
				kills = append(kills, k)
				mu.Unlock()
				if sink != nil {
					sink(k)
				}
			}
			return built(cfg)
		}
	})
	return func() []memoryguard.Kill {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(kills)
	}
}

type liveJudgeStep struct {
	at   time.Duration
	mib  uint64
	pid  int
	exit time.Duration
}

const liveJudgeNoExit = time.Duration(-1)

func liveJudgeReading(at time.Duration, mib uint64) liveJudgeStep {
	return liveJudgeStep{at: at, mib: mib}
}

func liveJudgeKill(at time.Duration, pid int, exit time.Duration) liveJudgeStep {
	return liveJudgeStep{at: at, pid: pid, exit: exit}
}

func liveJudgeWatch(traced bool, steps []liveJudgeStep) *controllerLiveWatch {
	w := &controllerLiveWatch{act: liveJudgeAct, traced: traced}
	var last uint64
	for _, s := range steps {
		if s.pid == 0 {
			last = s.mib * guardMiB
			w.observe(liveJudgeStart.Add(s.at), last, liveJudgeLimit)
			continue
		}
		w.sink(memoryguard.Kill{LauncherMemoryKill: shimwire.LauncherMemoryKill{
			PID: s.pid, Executable: "python3", SizeBytes: 64 * guardMiB, ReadingBytes: last, LimitBytes: liveJudgeLimit, At: liveJudgeStart.Add(s.at),
		}})
		if !traced {
			continue
		}
		i := len(w.traceCopy().kills) - 1
		if s.exit == liveJudgeNoExit {
			w.noteExit(i, time.Time{}, "it never exited")
		} else {
			w.noteExit(i, liveJudgeStart.Add(s.exit), "")
		}
	}
	return w
}

func liveJudgeRun(watch *controllerLiveWatch) *controllerLiveRun {
	return &controllerLiveRun{
		out: &controllerLiveLog{}, watch: watch, limit: liveJudgeLimit, mark: controllerLiveShare(liveJudgeLimit, liveJudgeAct),
		settings: memoryguard.Settings{ActPercent: liveJudgeAct, Interval: 100 * time.Millisecond},
	}
}

// TestTheControllerLiveTestBoundsTheFirstKillByTwoIntervalsAfterTheFirstReadingAtTheMark judges the
// guard's readings and first kill as the live test's watch records them, at fixed times.
func TestTheControllerLiveTestBoundsTheFirstKillByTwoIntervalsAfterTheFirstReadingAtTheMark(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	const noMark = "the guard ended pid=4242 with no reading of its at or above the mark 5704253440"
	for _, tc := range []struct {
		name     string
		steps    []liveJudgeStep
		wantTook time.Duration
		wantFail string
	}{
		{
			name: "a kill two intervals after the first reading at the mark",
			steps: []liveJudgeStep{
				liveJudgeReading(0, 5120), liveJudgeReading(100*ms, 5440), liveJudgeReading(200*ms, 5472), liveJudgeKill(300*ms, 4242, 0),
			},
			wantTook: 200 * ms,
		},
		{
			name: "a kill past two intervals after the first reading at the mark",
			steps: []liveJudgeStep{
				liveJudgeReading(0, 5120), liveJudgeReading(100*ms, 5440), liveJudgeReading(200*ms, 5472), liveJudgeReading(300*ms, 5504),
				liveJudgeKill(301*ms, 4242, 0),
			},
			wantTook: 201 * ms,
			wantFail: "the guard's first kill came 201ms after its first reading at or above the mark, past 2 intervals (200ms): " +
				"it acted at its reading number 3 at or above the mark, and its own processing, from that reading to the kill, took 1ms",
		},
		{
			name:     "a kill with no reading at the mark",
			steps:    []liveJudgeStep{liveJudgeReading(0, 5120), liveJudgeReading(100*ms, 5400), liveJudgeKill(150*ms, 4242, 0)},
			wantFail: noMark,
		},
		{
			name:     "a kill before the first reading at the mark",
			steps:    []liveJudgeStep{liveJudgeReading(0, 5120), liveJudgeKill(50*ms, 4242, 0), liveJudgeReading(100*ms, 5440)},
			wantFail: noMark,
		},
		{
			name:  "no kill and no reading at the mark",
			steps: []liveJudgeStep{liveJudgeReading(0, 5120), liveJudgeReading(100*ms, 5400)},
		},
		{
			name:  "no kill after a reading at the mark",
			steps: []liveJudgeStep{liveJudgeReading(0, 5120), liveJudgeReading(100*ms, 5440), liveJudgeReading(200*ms, 5472)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			took, fail := liveJudgeRun(liveJudgeWatch(false, tc.steps)).markToKill()
			if took != tc.wantTook || fail != tc.wantFail {
				t.Errorf("markToKill = %s, %q, want %s, %q", took, fail, tc.wantTook, tc.wantFail)
			}
		})
	}
}

// TestTheControllerLiveTestFailsAReadingTheGuardSkippedAndANonGrowerItEndedAfterAKill judges traces
// that the live test's watch builds from readings and kills at fixed times. The pids are above
// Linux's largest pid, so the watch finds no process to time and the trace keeps the exits set here.
func TestTheControllerLiveTestFailsAReadingTheGuardSkippedAndANonGrowerItEndedAfterAKill(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	const g1, g2, g3, sleeper = 1<<23 + 1, 1<<23 + 2, 1<<23 + 3, 1<<23 + 4
	growers := map[int]string{g1: "grower", g2: "grower", g3: "grower", sleeper: "sleeper"}
	const skipped = "the process of the guard's kill 1 of %d (pid=8388609, on its reading of 85.00%% of the limit at +0ms), " +
		"the last to exit of the 1 it killed at that reading, exited 40ms after the kill, and the guard's reading at +100ms was 85.50%%, " +
		"at or above the mark and 32 MiB above the reading at that kill, while its grower pid=8388610 lived, but the guard did not act on that reading: %s"
	for _, tc := range []struct {
		name       string
		names      map[int]string
		steps      []liveJudgeStep
		wantWentOn int
		wantFail   string
	}{
		{
			name:  "the guard goes on at each reading a grower step higher once the processes it killed exit",
			names: growers,
			steps: []liveJudgeStep{
				liveJudgeReading(0, 5440), liveJudgeKill(10*ms, g1, 40*ms), liveJudgeKill(12*ms, sleeper, 120*ms),
				liveJudgeReading(100*ms, 5472),
				liveJudgeReading(200*ms, 5504), liveJudgeKill(210*ms, g2, 260*ms),
				liveJudgeReading(300*ms, 5536), liveJudgeKill(310*ms, g3, 350*ms),
				liveJudgeReading(400*ms, 5120),
			},
			wantWentOn: 2,
		},
		{
			name:  "a killed process that never exits holds the guard",
			names: growers,
			steps: []liveJudgeStep{
				liveJudgeReading(0, 5440), liveJudgeKill(10*ms, g1, liveJudgeNoExit), liveJudgeReading(100*ms, 5472), liveJudgeReading(200*ms, 5504),
			},
		},
		{
			name:  "no grower lives at the later reading",
			names: map[int]string{g1: "grower", g2: "sleeper"},
			steps: []liveJudgeStep{liveJudgeReading(0, 5440), liveJudgeKill(10*ms, g1, 50*ms), liveJudgeReading(100*ms, 5472)},
		},
		{
			name:  "a kill of the next rise may end a non-grower",
			names: growers,
			steps: []liveJudgeStep{
				liveJudgeReading(0, 5440), liveJudgeKill(10*ms, g1, 50*ms), liveJudgeReading(100*ms, 5120),
				liveJudgeReading(200*ms, 5504), liveJudgeKill(210*ms, sleeper, 250*ms),
			},
			wantWentOn: 1,
		},
		{
			name:  "the guard skips a reading and acts on a later one",
			names: growers,
			steps: []liveJudgeStep{
				liveJudgeReading(0, 5440), liveJudgeKill(10*ms, g1, 50*ms), liveJudgeReading(100*ms, 5472),
				liveJudgeReading(200*ms, 5504), liveJudgeKill(210*ms, g2, 260*ms),
			},
			wantFail: fmt.Sprintf(skipped, 2, "its next kill, pid=8388610, acted on its reading at +200ms (86.00% of the limit)"),
		},
		{
			name:     "the guard skips a reading and ends nothing more",
			names:    growers,
			steps:    []liveJudgeStep{liveJudgeReading(0, 5440), liveJudgeKill(10*ms, g1, 50*ms), liveJudgeReading(100*ms, 5472)},
			wantFail: fmt.Sprintf(skipped, 1, "it ended nothing more"),
		},
		{
			name:  "a later kill of the same rise ends a non-grower while a grower lives",
			names: growers,
			steps: []liveJudgeStep{
				liveJudgeReading(0, 5440), liveJudgeKill(10*ms, g1, 50*ms), liveJudgeReading(100*ms, 5472), liveJudgeKill(110*ms, sleeper, 150*ms),
			},
			wantWentOn: 1,
			wantFail: "the guard's kill 2 of 2 at +110ms followed its kill 1 of the same rise and acted on a reading of 85.50% of the limit, " +
				"32 MiB above that kill's 85.00%, while its grower pid=8388610 lived, but it ended pid=8388612, the probe's sleeper " +
				`(executable="python3", size=67108864), and not a grower`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wentOn, fail := liveJudgeRun(liveJudgeWatch(true, tc.steps)).judgeTrace(tc.names)
			if wentOn != tc.wantWentOn || fail != tc.wantFail {
				t.Errorf("judgeTrace = %d, %q, want %d, %q", wentOn, fail, tc.wantWentOn, tc.wantFail)
			}
		})
	}
}

func liveJudgeIssueFacts(agentKills bool) issueLiveFacts {
	f := issueLiveFacts{
		agentKills: agentKills, tester: 501, reviewer: 502, ended: map[int]string{},
		reports: map[string][]shimwire.LauncherMemoryKill{"tester": nil, "reviewer": nil}, alive: map[int]bool{501: true, 502: true},
	}
	if agentKills {
		f.ended[501] = "agent"
		f.reports["tester"] = []shimwire.LauncherMemoryKill{{PID: 501, Executable: "omp", Sequence: 1, Cause: shimwire.MemoryKillCauseGuardAgent}}
		f.alive[501] = false
	} else {
		f.stopped, f.held = true, 30*time.Second
	}
	return f
}

// TestTheIssueLiveJudgeNamesTheFactThatFails judges the facts the issue pod's live test gathers,
// with agent kills on and off.
func TestTheIssueLiveJudgeNamesTheFactThatFails(t *testing.T) {
	t.Parallel()
	const off = "launcher: memory guard: off reason=the pod runs in a microVM, whose own kernel stops one process"
	reviewerReport := []shimwire.LauncherMemoryKill{{PID: 502, Executable: "omp", Sequence: 1}}
	for _, tc := range []struct {
		name       string
		agentKills bool
		flip       func(*issueLiveFacts)
		want       string
	}{
		{name: "agent kills on: the tester's agent ends by the agent rule", agentKills: true, flip: func(*issueLiveFacts) {},
			want: "checks=agent_rule,report_cause,reviewer_alive,pid1_alive,guard_on"},
		{name: "agent kills on: the tester's agent ends by another rule", agentKills: true, flip: func(f *issueLiveFacts) { f.ended[501] = "largest" },
			want: `failed checks: agent_rule (tester_agent=501 ended=true rule="largest" want="agent"); passed checks: report_cause,reviewer_alive,pid1_alive,guard_on`},
		{name: "agent kills on: the tester's agent has no ended line", agentKills: true, flip: func(f *issueLiveFacts) { delete(f.ended, 501) },
			want: `failed checks: agent_rule (tester_agent=501 ended=false rule="" want="agent"); passed checks: report_cause,reviewer_alive,pid1_alive,guard_on`},
		{name: "agent kills on: the report has the guard's plain cause", agentKills: true,
			flip: func(f *issueLiveFacts) { f.reports["tester"][0].Cause = shimwire.MemoryKillCauseGuard },
			want: `failed checks: report_cause (tester_reports=[pid=501 cause="" executable="omp" sequence=1] want pid=501 cause=guard-agent); passed checks: agent_rule,reviewer_alive,pid1_alive,guard_on`},
		{name: "agent kills on: the report comes on the reviewer's connection", agentKills: true,
			flip: func(f *issueLiveFacts) { f.reports["tester"], f.reports["reviewer"] = nil, f.reports["tester"] },
			want: `failed checks: report_cause (tester_reports=[none] want pid=501 cause=guard-agent); passed checks: agent_rule,reviewer_alive,pid1_alive,guard_on`},
		{name: "agent kills on: the reviewer's agent is gone", agentKills: true, flip: func(f *issueLiveFacts) { f.alive[502] = false },
			want: `failed checks: reviewer_alive (reviewer_agent=502 alive=false ended=false reported=false); passed checks: agent_rule,report_cause,pid1_alive,guard_on`},
		{name: "agent kills on: the reviewer's agent has an ended line", agentKills: true, flip: func(f *issueLiveFacts) { f.ended[502] = "largest" },
			want: `failed checks: reviewer_alive (reviewer_agent=502 alive=true ended=true reported=false); passed checks: agent_rule,report_cause,pid1_alive,guard_on`},
		{name: "agent kills on: a report names the reviewer's agent", agentKills: true, flip: func(f *issueLiveFacts) { f.reports["reviewer"] = reviewerReport },
			want: `failed checks: reviewer_alive (reviewer_agent=502 alive=true ended=false reported=true); passed checks: agent_rule,report_cause,pid1_alive,guard_on`},
		{name: "agent kills on: the guard is off", agentKills: true, flip: func(f *issueLiveFacts) { f.guardOff = off },
			want: `failed checks: guard_on (off_line="` + off + `"); passed checks: agent_rule,report_cause,reviewer_alive,pid1_alive`},
		{name: "agent kills off: the guard stops with nothing to end and both agents live", flip: func(*issueLiveFacts) {},
			want: "checks=stopped_nothing_to_end,no_agent_ended,agents_alive,pid1_alive,guard_on"},
		{name: "agent kills off: no stopped line", flip: func(f *issueLiveFacts) { f.stopped = false },
			want: `failed checks: stopped_nothing_to_end (stopped_line=false); passed checks: no_agent_ended,agents_alive,pid1_alive,guard_on`},
		{name: "agent kills off: the tester's agent has an ended line", flip: func(f *issueLiveFacts) { f.ended[501] = "largest" },
			want: `failed checks: no_agent_ended (held=30s want=30s tester_agent=501 ended=true reported=false reviewer_agent=502 ended=false reported=false); passed checks: stopped_nothing_to_end,agents_alive,pid1_alive,guard_on`},
		{name: "agent kills off: a report names the reviewer's agent", flip: func(f *issueLiveFacts) { f.reports["reviewer"] = reviewerReport },
			want: `failed checks: no_agent_ended (held=30s want=30s tester_agent=501 ended=false reported=false reviewer_agent=502 ended=false reported=true); passed checks: stopped_nothing_to_end,agents_alive,pid1_alive,guard_on`},
		{name: "agent kills off: the watch window is short", flip: func(f *issueLiveFacts) { f.held = 12 * time.Second },
			want: `failed checks: no_agent_ended (held=12s want=30s tester_agent=501 ended=false reported=false reviewer_agent=502 ended=false reported=false); passed checks: stopped_nothing_to_end,agents_alive,pid1_alive,guard_on`},
		{name: "agent kills off: the tester's agent is gone", flip: func(f *issueLiveFacts) { f.alive[501] = false },
			want: `failed checks: agents_alive (tester_agent=501 alive=false reviewer_agent=502 alive=true); passed checks: stopped_nothing_to_end,no_agent_ended,pid1_alive,guard_on`},
		{name: "agent kills off: the reviewer's agent is gone", flip: func(f *issueLiveFacts) { f.alive[502] = false },
			want: `failed checks: agents_alive (tester_agent=501 alive=true reviewer_agent=502 alive=false); passed checks: stopped_nothing_to_end,no_agent_ended,pid1_alive,guard_on`},
		{name: "agent kills off: the guard is off", flip: func(f *issueLiveFacts) { f.guardOff = off },
			want: `failed checks: guard_on (off_line="` + off + `"); passed checks: stopped_nothing_to_end,no_agent_ended,agents_alive,pid1_alive`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := liveJudgeIssueFacts(tc.agentKills)
			tc.flip(&f)
			pass, fail := issueLiveVerdict(issueLiveJudge(f))
			if got := pass + fail; got != tc.want || (pass == "") == (fail == "") {
				t.Errorf("the verdict is pass=%q fail=%q, want %q", pass, fail, tc.want)
			}
		})
	}
}

func liveJudgeWarmUpFacts() issueLiveWarmUpFacts {
	end := func(pid int) issueLiveEnd {
		return issueLiveEnd{pid: pid, fields: controllerLiveEnded{rule: "warm-up", reading: 5472 * guardMiB}, at: liveJudgeStart.Add(time.Millisecond), readingAt: liveJudgeStart}
	}
	mark := controllerLiveShare(liveJudgeLimit, liveJudgeAct)
	return issueLiveWarmUpFacts{
		leader: 701, children: []int{702}, ends: []issueLiveEnd{end(701), end(702)},
		commands: []issueLiveCommand{{pid: 711, name: "command-1", exited: true}},
		next:     controllerLiveReading{at: liveJudgeStart.Add(100 * time.Millisecond), reading: mark - 32*guardMiB, limit: liveJudgeLimit},
		mark:     mark,
		reports:  map[string][]shimwire.LauncherMemoryKill{"tester": nil, "reviewer": nil},
		agents:   []int{721, 722}, shims: []int{731, 732}, alive: map[int]bool{721: true, 722: true, 731: true, 732: true},
		pid1: true, guardStarted: true,
	}
}

// TestTheIssueLiveWarmUpJudgeNamesTheDecisionThatFails judges the facts the issue pod's live
// warm-up test gathers: one passing set, and for each decision of the judge sets that fail it.
func TestTheIssueLiveWarmUpJudgeNamesTheDecisionThatFails(t *testing.T) {
	t.Parallel()
	const off = "launcher: memory guard: off reason=the pod runs in a microVM, whose own kernel stops one process"
	all := []string{"warm_up_first", "whole_set", "no_command_ended", "next_reading_below_mark", "no_warm_up_report", "agents_alive", "pid1_alive", "guard_on"}
	if pass, fail := issueLiveVerdict(issueLiveWarmUpJudge(liveJudgeWarmUpFacts())); pass != "checks="+strings.Join(all, ",") || fail != "" {
		t.Fatalf("the warm-up verdict of the passing facts is pass=%q fail=%q, want every check passed: %v", pass, fail, all)
	}
	endOf := func(f *issueLiveWarmUpFacts, pid int, rule string, at time.Duration) issueLiveEnd {
		e := f.ends[0]
		e.pid, e.fields.rule, e.readingAt = pid, rule, liveJudgeStart.Add(at)
		return e
	}
	for _, tc := range []struct {
		name       string
		flip       func(*issueLiveWarmUpFacts)
		wantFailed []string
		wantDetail string
	}{
		{name: "the leader's end has another rule", flip: func(f *issueLiveWarmUpFacts) { f.ends[0].fields.rule = "largest" },
			wantFailed: []string{"warm_up_first"}, wantDetail: `first_pid=701 rule="largest" want_pid=701 rule=warm-up`},
		{name: "the child ends before the leader", flip: func(f *issueLiveWarmUpFacts) { f.ends[0], f.ends[1] = f.ends[1], f.ends[0] },
			wantFailed: []string{"warm_up_first", "whole_set"}, wantDetail: `first_pid=702 rule="warm-up" want_pid=701 rule=warm-up`},
		{name: "nothing ends", flip: func(f *issueLiveWarmUpFacts) { f.ends = nil },
			wantFailed: []string{"warm_up_first", "whole_set"}, wantDetail: `first_pid=0 rule="" want_pid=701 rule=warm-up`},
		{name: "the child ends at a later reading", flip: func(f *issueLiveWarmUpFacts) { f.ends[1].readingAt = liveJudgeStart.Add(100 * time.Millisecond) },
			wantFailed: []string{"whole_set"}},
		{name: "another process ends between the leader and its child",
			flip: func(f *issueLiveWarmUpFacts) {
				f.ends = []issueLiveEnd{f.ends[0], endOf(f, 799, "warm-up", 0), f.ends[1]}
			},
			wantFailed: []string{"whole_set"}},
		{name: "the child does not end", flip: func(f *issueLiveWarmUpFacts) { f.ends = f.ends[:1] },
			wantFailed: []string{"whole_set"}},
		{name: "the guard ends a command", flip: func(f *issueLiveWarmUpFacts) { f.ends = append(f.ends, endOf(f, 711, "new", 200*time.Millisecond)) },
			wantFailed: []string{"no_command_ended"}},
		{name: "a command exits with status 1", flip: func(f *issueLiveWarmUpFacts) { f.commands[0].status = syscall.WaitStatus(1 << 8) },
			wantFailed: []string{"no_command_ended"}},
		{name: "a command dies by SIGKILL", flip: func(f *issueLiveWarmUpFacts) { f.commands[0].status = syscall.WaitStatus(syscall.SIGKILL) },
			wantFailed: []string{"no_command_ended"}},
		{name: "a command has not exited", flip: func(f *issueLiveWarmUpFacts) { f.commands[0].exited = false },
			wantFailed: []string{"no_command_ended"}},
		{name: "no command ran", flip: func(f *issueLiveWarmUpFacts) { f.commands = nil },
			wantFailed: []string{"no_command_ended"}},
		{name: "the next reading is at the mark", flip: func(f *issueLiveWarmUpFacts) { f.next.reading = f.mark },
			wantFailed: []string{"next_reading_below_mark"}, wantDetail: "next_at=2026-12-30T12:00:00.100Z reading=5704253440 mark=5704253440"},
		{name: "no reading comes after the first end", flip: func(f *issueLiveWarmUpFacts) { f.next = controllerLiveReading{} },
			wantFailed: []string{"next_reading_below_mark"}, wantDetail: "next_at=0001-01-01T00:00:00.000Z reading=0 mark=5704253440"},
		{name: "a report names the leader", flip: func(f *issueLiveWarmUpFacts) { f.reports["tester"] = []shimwire.LauncherMemoryKill{{PID: 701}} },
			wantFailed: []string{"no_warm_up_report"}},
		{name: "a report names the child", flip: func(f *issueLiveWarmUpFacts) { f.reports["reviewer"] = []shimwire.LauncherMemoryKill{{PID: 702}} },
			wantFailed: []string{"no_warm_up_report"}},
		{name: "a shim is gone", flip: func(f *issueLiveWarmUpFacts) { f.alive[732] = false },
			wantFailed: []string{"agents_alive"}, wantDetail: "agents=[721 722] shims=[731 732] alive=map[721:true 722:true 731:true 732:false]"},
		{name: "one agent is missing", flip: func(f *issueLiveWarmUpFacts) { f.agents = f.agents[:1] },
			wantFailed: []string{"agents_alive"}, wantDetail: "agents=[721] shims=[731 732] alive=map[721:true 722:true 731:true 732:true]"},
		{name: "the test is not the container's first process", flip: func(f *issueLiveWarmUpFacts) { f.pid1 = false },
			wantFailed: []string{"pid1_alive"}, wantDetail: "the test is alive to write this verdict; pid1=false"},
		{name: "the guard never started", flip: func(f *issueLiveWarmUpFacts) { f.guardStarted = false },
			wantFailed: []string{"guard_on"}, wantDetail: `started=false off_line=""`},
		{name: "the guard is off", flip: func(f *issueLiveWarmUpFacts) { f.guardOff = off },
			wantFailed: []string{"guard_on"}, wantDetail: `started=true off_line="` + off + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := liveJudgeWarmUpFacts()
			tc.flip(&f)
			checks := issueLiveWarmUpJudge(f)
			var names, failed []string
			detail := ""
			for _, c := range checks {
				names = append(names, c.name)
				if !c.ok {
					failed = append(failed, c.name)
					if detail == "" {
						detail = c.detail
					}
				}
			}
			if !slices.Equal(names, all) || !slices.Equal(failed, tc.wantFailed) {
				t.Fatalf("the judge's checks are %v with %v failed, want %v with %v failed", names, failed, all, tc.wantFailed)
			}
			if tc.wantDetail != "" && detail != tc.wantDetail {
				t.Errorf("the failed check %s says %q, want %q", failed[0], detail, tc.wantDetail)
			}
		})
	}
}
