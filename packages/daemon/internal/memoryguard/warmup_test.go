package memoryguard

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests of the CodeGraph warm-up's place in the guard's order of ends: at each
// decision the order of ends ranks, the guard ends the largest warm-up set (Class.WarmUp) whose
// whole sizes hold the floor before every other process, in one batch, each kill by rule=warm-up;
// every ended line names the decision's largest set (warm_up) and whether it is the decision's
// first kill (first); and no kill of a process of a set reaches the sink, whatever rule ended it.
// The urgent rule, the wait after a kill and the give-up decide as they do with no set. The
// readings are around harnessStart's: at podLimit its mark is 3481.6 MiB, its band starts at 3072
// MiB, its floor is 409.6 MiB and its urgent share is 3788.8 MiB.

// warmUpClasses is a classifier that gives each process the class classes names for it, and every
// other process the role tester, unprotected and of no set. A test may change a class between two
// readings (set): the scans of every process ask it on goroutines of their own.
type warmUpClasses struct {
	mu      sync.Mutex
	classes map[int]Class
}

func (w *warmUpClasses) classify(t *Table) map[int]Class {
	w.mu.Lock()
	defer w.mu.Unlock()
	return classifyAgents(w.classes)(t)
}

func (w *warmUpClasses) set(pid int, class Class) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.classes[pid] = class
}

// newWarmUpClasses is a warmUpClasses that protects pid 100 and, where marked is set, marks each
// pid of sets as of the set of the warm-up sets names for it; where it is not, it marks none for
// the unmarked control.
func newWarmUpClasses(marked bool, sets map[int]int) *warmUpClasses {
	w := &warmUpClasses{classes: map[int]Class{100: {Role: "tester", Protected: true}}}
	if marked {
		for pid, leader := range sets {
			w.classes[pid] = Class{Role: "tester", WarmUp: leader}
		}
	}
	return w
}

// warmUpProcess is a process of a warm-up set, pid under ppid, holding anon bytes: node on
// codegraph.js with an argument of its own, so that none runs another's program and the fork
// discount takes nothing off any of them (discountForks).
func warmUpProcess(pid, ppid int, anon uint64) fakeProcess {
	return fakeProcess{pid: pid, ppid: ppid, exe: "/opt/codegraph/bin/node",
		args: []string{"node", "/opt/codegraph/lib/dist/bin/codegraph.js", "part" + strconv.Itoa(pid)}, anon: anon}
}

// warmUpRig is an issue pod's guard over a fake pod whose agent, pid 100, holds 2 GiB and is
// protected, beside the processes the test adds, classified by classes. A killed process exits at
// its kill and frees nothing.
type warmUpRig struct {
	pod     *fakePod
	h       *harness
	classes *warmUpClasses
}

// newWarmUpRig is a warmUpRig of procs, sets marked where marked is set (newWarmUpClasses).
func newWarmUpRig(t *testing.T, marked bool, sets map[int]int, procs ...fakeProcess) *warmUpRig {
	t.Helper()
	pod := newFakePod(t)
	pod.add(agent(2 * gib))
	pod.add(procs...)
	classes := newWarmUpClasses(marked, sets)
	h := newIssueHarness(t, pod, classes.classify)
	h.signal.onKill = exitFreeing(pod, 0)
	return &warmUpRig{pod: pod, h: h, classes: classes}
}

// read has the guard take a reading of reading MiB: its first reading starts it.
func (r *warmUpRig) read(reading uint64) {
	r.h.t.Helper()
	r.pod.setAnon(reading * mib)
	if r.h.cancel == nil {
		r.h.run()
		return
	}
	r.h.tick()
}

// warmUpEnded is one of the guard's ended lines as these tests read it, from the fields before
// `executable="`: the process it ended, the rule that put it first, where its sizes came from, and
// the decision's largest warm-up set (warm_up) and whether it is the decision's first kill (first).
type warmUpEnded struct {
	pid                        int
	rule, sizes, warmUp, first string
}

// warmUpEndedLines are the guard's ended lines in h's log, in order.
func warmUpEndedLines(h *harness) []warmUpEnded {
	var out []warmUpEnded
	for _, line := range h.log.with("ended ") {
		fields, _, _ := strings.Cut(strings.TrimPrefix(line, linePrefix+"ended "), ` executable="`)
		var e warmUpEnded
		for _, field := range strings.Fields(fields) {
			key, value, _ := strings.Cut(field, "=")
			switch key {
			case "pid":
				e.pid, _ = strconv.Atoi(value)
			case "rule":
				e.rule = value
			case "sizes":
				e.sizes = value
			case "warm_up":
				e.warmUp = value
			case "first":
				e.first = value
			}
		}
		out = append(out, e)
	}
	return out
}

// setOf is the warm_up a line writes for a set of n MiB.
func setOf(n uint64) string { return strconv.FormatUint(n*mib, 10) }

// batch is the lines of one decision that ends pids, the first by rule first and each other by rule
// rest, every one of them with sizes and warmUp.
func batch(sizes, warmUp string, first string, pids []int, rest string) []warmUpEnded {
	var out []warmUpEnded
	for i, pid := range pids {
		e := warmUpEnded{pid: pid, rule: rest, sizes: sizes, warmUp: warmUp, first: "no"}
		if i == 0 {
			e.rule, e.first = first, "yes"
		}
		out = append(out, e)
	}
	return out
}

// beside is the lines of the kills a decision sends after its first, of pids, each by rule, every
// one of them with sizes and warmUp.
func beside(sizes, warmUp, rule string, pids ...int) []warmUpEnded {
	var out []warmUpEnded
	for _, pid := range pids {
		out = append(out, warmUpEnded{pid: pid, rule: rule, sizes: sizes, warmUp: warmUp, first: "no"})
	}
	return out
}

// requireSignals fails unless h's guard has signalled exactly pids, in order.
func requireSignals(t *testing.T, h *harness, pids ...int) {
	t.Helper()
	if got := h.signal.kills(); !slices.Equal(got, pids) {
		t.Fatalf("the guard signalled %v, want %v; the log:\n%s", got, pids, strings.Join(h.log.all(), "\n"))
	}
}

// requireLines fails unless h's guard's ended lines from the from-th on are want, and each process
// it signalled has one ended line, in the order of the signals: no process is signalled or lined
// twice.
func requireLines(t *testing.T, h *harness, from int, want []warmUpEnded) {
	t.Helper()
	lines := warmUpEndedLines(h)
	if from > len(lines) || !slices.Equal(lines[from:], want) {
		t.Fatalf("the ended lines from line %d are %+v, want %+v; the log:\n%s", from, lines[min(from, len(lines)):], want, strings.Join(h.log.all(), "\n"))
	}
	var lined []int
	for _, e := range lines {
		lined = append(lined, e.pid)
	}
	if signalled := h.signal.kills(); !slices.Equal(lined, signalled) {
		t.Fatalf("the ended lines name %v, want one for each process signalled, %v, in that order", lined, signalled)
	}
}

// requireReports fails unless the reports h's guard handed its sink are of pids, in order.
func requireReports(t *testing.T, h *harness, pids ...int) {
	t.Helper()
	var got []int
	for _, k := range h.killed() {
		got = append(got, k.PID)
	}
	if !slices.Equal(got, pids) {
		t.Fatalf("the sink took the reports of %v, want %v; the log:\n%s", got, pids, strings.Join(h.log.all(), "\n"))
	}
}

// theSet is the warm-up set of pid 500 split across the warm-up, its child pid 501 and its
// grandchild pid 502, at 300, 150 and 50 MiB: 500 MiB, over the floor.
func theSet() []fakeProcess {
	return []fakeProcess{warmUpProcess(500, 1, 300*mib), warmUpProcess(501, 500, 150*mib), warmUpProcess(502, 501, 50*mib)}
}

var theSetOf = map[int]int{500: 500, 501: 500, 502: 500}

// twoSets are the warm-up set of pid 500, 400 and 200 MiB with its child pid 501, 600 MiB, and
// that of pid 600, 300 and 150 MiB with its child pid 601, 450 MiB: both hold the floor.
func twoSets() ([]fakeProcess, map[int]int) {
	return []fakeProcess{
		warmUpProcess(500, 1, 400*mib), warmUpProcess(501, 500, 200*mib),
		warmUpProcess(600, 2, 300*mib), warmUpProcess(601, 600, 150*mib),
	}, map[int]int{500: 500, 501: 500, 600: 600, 601: 600}
}

// The held-growth decision, the reading at the mark below the urgent share where a held process
// grew by the band's reads: the set of pid 500, flat at 500 MiB, beside pid 300, which grows 20 MiB
// at each band reading, and pid 301. In the unmarked control the grower ends first by rule=grew.
func heldGrowth(t *testing.T, marked bool) *warmUpRig {
	t.Helper()
	grower := stepCommand(300, 200*mib)
	r := newWarmUpRig(t, marked, theSetOf, append(theSet(), grower, stepCommand(301, 100*mib))...)
	r.read(3100)
	r.pod.resize(&grower, 220*mib)
	r.read(3200)
	r.pod.resize(&grower, 240*mib)
	r.read(3500)
	return r
}

// The held-urgent-early decision, an urgent reading at the mark where a held process grew, whose
// first kill goes before the search: the set of pid 500 beside pid 300, a grower of the band, pid
// 301, and pid 310, started since the band's last reading. In the unmarked control pid 300 ends
// first by rule=grew, and pid 310, new to the stay with memory of its own, by the urgent rule.
func heldUrgentEarly(t *testing.T, marked bool) *warmUpRig {
	t.Helper()
	grower := stepCommand(300, 200*mib)
	r := newWarmUpRig(t, marked, theSetOf, append(theSet(), grower, stepCommand(301, 100*mib))...)
	r.read(3100)
	r.pod.resize(&grower, 220*mib)
	r.read(3200)
	r.pod.resize(&grower, 240*mib)
	r.pod.add(stepCommand(310, 250*mib))
	r.read(3800)
	return r
}

// The two-set give-up of Verification v6: an issue pod's agent, of a role whose acknowledgement
// carries AgentKills, beside the set of pid 500 (600 MiB) and the set of pid 600 (450 MiB), both
// steady and over the floor, every reading below the urgent share. The reading at the mark ends
// the larger set; the agent then grows by 500 MiB, more than the floor, so the reading never falls,
// and at the reading the wait passes at the guard would give the rise up.
func giveUpBesideTwoSets(t *testing.T) *harness {
	t.Helper()
	pod := newFakePod(t)
	tester := agentProcess(100, 1500*mib)
	procs, sets := twoSets()
	pod.add(tester)
	pod.add(procs...)
	classes := map[int]Class{100: agentOf("tester")}
	for pid, leader := range sets {
		classes[pid] = Class{Role: "tester", WarmUp: leader}
	}
	h := agentHarness(t, pod, classes, "tester")
	h.signal.onKill = exitFreeing(pod, 0)
	baseStay(h)
	pod.setAnon(3500 * mib)
	h.tick()
	requireSignals(t, h, 500, 501)
	pod.resize(&tester, 2000*mib)
	h.tick()
	requireSignals(t, h, 500, 501)
	h.tickAfter(harnessStart.Wait)
	return h
}

// requireGaveUpToTheAgent fails unless the two-set give-up ended the larger set, then the grown
// agent by rule=agent, and never signalled the second set.
func requireGaveUpToTheAgent(t *testing.T, h *harness) {
	t.Helper()
	requireSignals(t, h, 500, 501, 100)
	requireLines(t, h, 0, append(batch(sizesBand, setOf(600), ruleWarmUp, []int{500, 501}, ruleWarmUp),
		warmUpEnded{pid: 100, rule: ruleAgent, sizes: sizesReading, warmUp: setOf(450), first: "yes"}))
	requireAgentKill(h, 0, 100, "tester", 2000*mib, 3500*mib)
	requireReports(t, h, 100)
}

// At every decision the order of ends ranks, the warm-up set that holds the floor ends first, all
// of it in one batch, the warm-up first and then the rest of the set in the decision's order, each
// by rule=warm-up: before a grower, a process new to the stay, a process started since the band's
// last reading and the largest. The urgent rule still ends beside the batch what it ends with no
// set, after it; the urgent selector of the wait keeps its choice where the order puts another
// process first; and at an urgent reading of the wait, a set whose warm-up the kill before ended
// is a set no more at the reads again before the full read. Each row reads the guard's signals,
// lines and sink, and where the row's decision is the first, the ordinary choice from a control
// that marks no set.
func TestMemoryGuardWarmUpPriorityDecisionPaths(t *testing.T) {
	t.Run("held-growth: the set before a grower of the band", func(t *testing.T) {
		r := heldGrowth(t, true)
		requireSignals(t, r.h, 500, 501, 502)
		requireLines(t, r.h, 0, batch(sizesBand, setOf(500), ruleWarmUp, []int{500, 501, 502}, ruleWarmUp))
		requireReports(t, r.h)
		control := heldGrowth(t, false)
		requireLines(t, control.h, 0, batch(sizesBand, warmUpNone, ruleGrew, []int{300}, ""))
	})

	t.Run("held-growth at exactly the floor", func(t *testing.T) {
		run := func(marked bool) *warmUpRig {
			grower := stepCommand(300, 200*mib)
			r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500},
				warmUpProcess(500, 1, 300*mib), warmUpProcess(501, 500, 100*mib), grower, stepCommand(301, 100*mib))
			// At 4000 MiB the floor is 400 MiB exactly, the set's size; the mark is 3400 MiB.
			r.pod.setLimit(strconv.FormatUint(stepLimit, 10))
			r.read(3050)
			r.pod.resize(&grower, 220*mib)
			r.read(3100)
			r.pod.resize(&grower, 240*mib)
			r.read(3450)
			return r
		}
		r := run(true)
		requireLines(t, r.h, 0, batch(sizesBand, setOf(400), ruleWarmUp, []int{500, 501}, ruleWarmUp))
		requireReports(t, r.h)
		requireLines(t, run(false).h, 0, batch(sizesBand, warmUpNone, ruleGrew, []int{300}, ""))
	})

	t.Run("held-reread: the set before a process started since, on the decision's sizes", func(t *testing.T) {
		run := func(marked bool) *warmUpRig {
			r := newWarmUpRig(t, marked, theSetOf, append(theSet(), stepCommand(301, 100*mib))...)
			r.read(3100)
			r.read(3200)
			r.pod.add(stepCommand(310, 250*mib))
			r.read(3500)
			return r
		}
		r := run(true)
		requireLines(t, r.h, 0, batch(sizesSearch, setOf(500), ruleWarmUp, []int{500, 501, 502}, ruleWarmUp))
		requireReports(t, r.h)
		requireLines(t, run(false).h, 0, batch(sizesSearch, warmUpNone, ruleNew, []int{310}, ""))
	})

	t.Run("held: an ended leader gives its orphan no set priority", func(t *testing.T) {
		for _, decision := range []struct {
			name        string
			started     bool
			pid         int
			rule, sizes string
		}{
			{"held-growth", false, 300, ruleGrew, sizesBand},
			{"held-reread-search", true, 310, ruleNew, sizesSearch},
		} {
			t.Run(decision.name, func(t *testing.T) {
				for _, leader := range []struct {
					name  string
					taken bool
				}{
					{"exited", false},
					{"PID replaced", true},
				} {
					t.Run(leader.name, func(t *testing.T) {
						run := func(marked bool) {
							grower, child := stepCommand(300, 200*mib), warmUpProcess(501, 500, 50*mib)
							r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500},
								warmUpProcess(500, 1, 450*mib), child, grower, stepCommand(301, 100*mib))
							r.read(3100)
							if !decision.started {
								r.pod.resize(&grower, 220*mib)
							}
							r.read(3200)
							// The held table still has the leader's old identity and the set's 500 MiB.
							if leader.taken {
								r.classes.set(500, Class{Role: "tester", Protected: true})
								r.pod.add(fakeProcess{pid: 500, ppid: 1, start: 7777, args: []string{"python3", "reused.py"}, anon: 10 * mib})
							} else {
								r.pod.remove(500)
							}
							child.ppid = 1
							r.classes.set(501, Class{Role: "tester"})
							r.pod.add(child)
							if decision.started {
								r.pod.add(stepCommand(310, 250*mib))
							} else {
								r.pod.resize(&grower, 240*mib)
							}
							r.read(3500)
							requireSignals(t, r.h, decision.pid)
							requireLines(t, r.h, 0, batch(decision.sizes, warmUpNone, decision.rule, []int{decision.pid}, ""))
							requireReports(t, r.h, decision.pid)
							// A later ordinary kill of the orphan still sends no marked report.
							r.pod.resize(&child, 500*mib)
							r.read(3490)
							requireSignals(t, r.h, decision.pid, 501)
							requireLines(t, r.h, 1, batch(sizesReading, warmUpNone, ruleGrew, []int{501}, ""))
							if marked {
								requireReports(t, r.h, decision.pid)
							} else {
								requireReports(t, r.h, decision.pid, 501)
							}
						}
						run(true)
						run(false)
					})
				}
			})
		}
	})

	t.Run("held-urgent-early: the set before the urgent rule's ends, which stay today's", func(t *testing.T) {
		r := heldUrgentEarly(t, true)
		requireLines(t, r.h, 0, append(batch(sizesSearch, setOf(500), ruleWarmUp, []int{500, 501, 502}, ruleWarmUp),
			beside(sizesSearch, setOf(500), ruleUrgent, 300, 310)...))
		requireReports(t, r.h, 300, 310)
		control := heldUrgentEarly(t, false)
		requireLines(t, control.h, 0, append(batch(sizesSearch, warmUpNone, ruleGrew, []int{300}, ""),
			warmUpEnded{pid: 310, rule: ruleUrgent, sizes: sizesSearch, warmUp: warmUpNone, first: "no"}))
		// The later readings keep the batch: the next reading of the wait signals none of it again.
		r.read(3800)
		requireSignals(t, r.h, 500, 501, 502, 300, 310)
	})

	t.Run("held-urgent-search: the set before the urgent rule's ends and the read-on's", func(t *testing.T) {
		run := func(marked bool) *warmUpRig {
			r := newWarmUpRig(t, marked, theSetOf, append(theSet(), stepCommand(301, 100*mib))...)
			_, perRead := slowMark(r.h)
			r.read(3100)
			r.read(3200)
			r.pod.add(stepCommand(310, 250*mib), stepCommand(311, 200*mib))
			// Each smaps read at the mark takes 60 ms: the decision reads pid 311 alone, and the
			// read-on after its kills reads pid 310.
			perRead.Store(int64(60 * time.Millisecond))
			r.read(3800)
			return r
		}
		r := run(true)
		requireLines(t, r.h, 0, append(batch(sizesSearch, setOf(500), ruleWarmUp, []int{500, 501, 502}, ruleWarmUp),
			warmUpEnded{pid: 311, rule: ruleUrgent, sizes: sizesSearch, warmUp: setOf(500), first: "no"},
			warmUpEnded{pid: 310, rule: ruleUrgent, sizes: sizesSearch, warmUp: setOf(500), first: "no"}))
		requireReports(t, r.h, 311, 310)
		requireLines(t, run(false).h, 0, append(batch(sizesSearch, warmUpNone, ruleNew, []int{311}, ""),
			warmUpEnded{pid: 310, rule: ruleUrgent, sizes: sizesSearch, warmUp: warmUpNone, first: "no"}))
	})

	t.Run("fresh-assessment: the set before the largest new process", func(t *testing.T) {
		run := func(marked bool) *warmUpRig {
			r := newWarmUpRig(t, marked, theSetOf, append(theSet(), stepCommand(320, 400*mib))...)
			r.read(3500)
			return r
		}
		r := run(true)
		requireLines(t, r.h, 0, batch(sizesReading, setOf(500), ruleWarmUp, []int{500, 501, 502}, ruleWarmUp))
		requireReports(t, r.h)
		requireLines(t, run(false).h, 0, batch(sizesReading, warmUpNone, ruleNew, []int{320}, ""))
	})

	t.Run("wait-fallen: after a fall, the other set before the next in the order", func(t *testing.T) {
		procs, sets := twoSets()
		r := newWarmUpRig(t, true, sets, append(procs, stepCommand(320, 350*mib))...)
		r.read(3100)
		r.read(3200)
		r.read(3500)
		requireLines(t, r.h, 0, batch(sizesBand, setOf(600), ruleWarmUp, []int{500, 501}, ruleWarmUp))
		r.read(3490)
		requireLines(t, r.h, 2, batch(sizesReading, setOf(450), ruleWarmUp, []int{600, 601}, ruleWarmUp))
		requireReports(t, r.h)
	})

	t.Run("wait-grown: with a grower since the kill and no fall, the other set before the grower", func(t *testing.T) {
		procs, sets := twoSets()
		next := stepCommand(320, 350*mib)
		r := newWarmUpRig(t, true, sets, append(procs, next)...)
		r.read(3100)
		r.read(3200)
		r.read(3500)
		requireSignals(t, r.h, 500, 501)
		r.pod.resize(&next, 400*mib)
		r.read(3520)
		requireLines(t, r.h, 2, batch(sizesReading, setOf(450), ruleWarmUp, []int{600, 601}, ruleWarmUp))
		requireReports(t, r.h)
	})

	t.Run("wait-urgent-selector", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			// started is the size of pid 330, which starts during the stay: the urgent rule ends it
			// at an urgent reading of the wait, and it is the reason to act.
			started uint64
			want    []warmUpEnded
		}{
			{"the order puts another first: the urgent selector's choice and no set", 300 * mib,
				[]warmUpEnded{{pid: 330, rule: ruleUrgent, sizes: sizesReading, warmUp: setOf(500), first: "yes"}}},
			{"the urgent selector takes the order's first: the set first, the urgent rule's end beside it", 450 * mib,
				append(batch(sizesReading, setOf(500), ruleWarmUp, []int{600, 601}, ruleWarmUp),
					warmUpEnded{pid: 330, rule: ruleUrgent, sizes: sizesReading, warmUp: setOf(500), first: "no"})},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sets := map[int]int{500: 500, 501: 500, 600: 600, 601: 600}
				r := newWarmUpRig(t, true, sets,
					warmUpProcess(500, 1, 500*mib), warmUpProcess(501, 500, 200*mib),
					warmUpProcess(600, 2, 400*mib), warmUpProcess(601, 600, 100*mib))
				r.read(3100)
				r.pod.add(stepCommand(330, tc.started))
				r.read(3200)
				r.read(3300)
				r.read(3500)
				requireSignals(t, r.h, 500, 501)
				// Nothing grew and the reading did not fall: the wait goes on.
				r.read(3500)
				requireSignals(t, r.h, 500, 501)
				r.read(3800)
				requireLines(t, r.h, 2, tc.want)
			})
		}
	})

	t.Run("urgent-rereads", func(t *testing.T) {
		start := func(t *testing.T) (*warmUpRig, *fakeProcess) {
			procs, sets := twoSets()
			grower := stepCommand(300, 200*mib)
			r := newWarmUpRig(t, true, sets, append(procs, grower, stepCommand(301, 100*mib))...)
			r.read(3100)
			r.read(3200)
			r.read(3300)
			r.read(3900)
			requireLines(t, r.h, 0, batch(sizesBand, setOf(600), ruleWarmUp, []int{500, 501}, ruleWarmUp))
			return r, &grower
		}
		t.Run("a grower the reads again find: the set first, the grower by the urgent sweep", func(t *testing.T) {
			r, grower := start(t)
			r.pod.resize(grower, 250*mib)
			r.read(3900)
			requireLines(t, r.h, 2, append(batch(sizesReading, setOf(450), ruleWarmUp, []int{600, 601}, ruleWarmUp),
				warmUpEnded{pid: 300, rule: ruleUrgent, sizes: sizesReading, warmUp: setOf(450), first: "no"}))
			requireReports(t, r.h, 300)
		})
		t.Run("no early kill: the full read's ranked decision takes the set", func(t *testing.T) {
			r, _ := start(t)
			r.read(3850)
			requireLines(t, r.h, 2, batch(sizesReading, setOf(450), ruleWarmUp, []int{600, 601}, ruleWarmUp))
			requireReports(t, r.h)
		})

		// A kill by the ordinary order ends the warm-up of a set under the floor at the reading at the
		// mark: pid 500, the largest process new to the stay, of 400 MiB with its children pids 501
		// and 502. They pass to a reaper, so the next classification marks them no more, and the
		// warm-up's pid names no process or, where taken, another process. At the urgent reading of
		// the wait pid 501 has grown since the kill, and the set the reading before read, pid 501 at
		// its read again and pid 502 at its size there, would hold the floor: it is a set no more,
		// so the reads again before the full read end pid 501 by the ordinary order, rule=grew, and
		// leave its flat sibling pid 502, and neither process of the set reports its kill. The
		// unmarked control ends the same processes and reports each.
		ended := func(t *testing.T, marked, taken bool) *warmUpRig {
			t.Helper()
			orphan, sibling := warmUpProcess(501, 500, 60*mib), warmUpProcess(502, 500, 40*mib)
			r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500, 502: 500},
				warmUpProcess(500, 1, 300*mib), orphan, sibling, stepCommand(301, 100*mib))
			if taken {
				exit := exitFreeing(r.pod, 0)
				r.h.signal.onKill = func(pid int) bool {
					if pid != 500 {
						return exit(pid)
					}
					// Another process takes the warm-up's pid as the warm-up exits.
					r.classes.set(500, Class{Role: "tester", Protected: true})
					r.pod.add(fakeProcess{pid: 500, ppid: 100, start: 7777, args: []string{"python3", "reused.py"}, anon: 10 * mib})
					return true
				}
			}
			r.read(3500)
			requireSignals(t, r.h, 500)
			for _, fp := range []*fakeProcess{&orphan, &sibling} {
				r.classes.set(fp.pid, Class{Role: "tester"})
				fp.ppid = 1
			}
			r.pod.add(sibling)
			r.pod.resize(&orphan, 380*mib)
			r.read(3800)
			return r
		}
		for _, tc := range []struct {
			name  string
			taken bool
		}{
			{"a set whose warm-up the kill before ended: today's order at the reads again", false},
			{"a set whose warm-up's pid another process took: today's order at the reads again", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := ended(t, true, tc.taken)
				requireSignals(t, r.h, 500, 501)
				requireLines(t, r.h, 0, []warmUpEnded{
					{pid: 500, rule: ruleNew, sizes: sizesReading, warmUp: setOf(400), first: "yes"},
					{pid: 501, rule: ruleGrew, sizes: sizesReading, warmUp: warmUpNone, first: "yes"},
				})
				requireReports(t, r.h)
				control := ended(t, false, tc.taken)
				requireSignals(t, control.h, 500, 501)
				requireReports(t, control.h, 500, 501)
			})
		}
	})

	t.Run("after-stop: at a step, the set before the order's first", func(t *testing.T) {
		run := func(marked bool) *harness {
			pod := newFakePod(t)
			pod.add(agent(3*gib), warmUpProcess(500, 1, 100*mib), stepCommand(300, 250*mib))
			classes := newWarmUpClasses(marked, map[int]int{500: 500, 501: 500, 502: 500})
			h := afterGiveUp(t, pod, classes.classify, func(h *harness) { h.signal.onKill = exitFreeing(pod, 0) })
			// The set now holds 400 MiB, the floor exactly at stepLimit.
			pod.add(warmUpProcess(501, 500, 200*mib), warmUpProcess(502, 501, 100*mib))
			readAndTick(h, 3500*mib+oneStep-kib)
			requireSignals(t, h)
			readAndTick(h, 3500*mib+oneStep)
			return h
		}
		h := run(true)
		requireLines(t, h, 0, batch(sizesReading, setOf(400), ruleWarmUp, []int{500, 501, 502}, ruleWarmUp))
		requireReports(t, h)
		requireLines(t, run(false), 0, batch(sizesReading, warmUpNone, ruleNew, []int{300}, ""))
	})
}

// Of two warm-up sets or more that hold the floor, the larger by the whole sizes of its processes
// ends first, of equal sizes the one whose warm-up has the lower pid, whatever role or shim each is
// of; below the urgent share the next set is the first end of the next decision, after a fall that
// leaves the reading at the mark. At an urgent reading the urgent rule still ends beside the batch
// a process of the second set that grew over the window.
func TestMemoryGuardChoosesWarmUpSetsByTheirWholeSize(t *testing.T) {
	// set is a warm-up set: the warm-up's pid, role and parent, and its size and its child's, in
	// MiB; the child's pid is the warm-up's and one.
	type set struct {
		leader              int
		role                string
		ppid                int
		leaderMiB, childMiB uint64
		// fork has the child run the warm-up's executable with its arguments, a fork whose rank
		// takes the warm-up's size off its own (discountForks).
		fork bool
	}
	for _, tc := range []struct {
		name string
		sets []set
		// ends are the sets, by leader, in the order the decisions end them, and sizes each one's
		// size in MiB.
		ends  []int
		sizes []uint64
	}{
		{"two roles' sets", []set{{500, "tester", 1, 400, 200, false}, {600, "reviewer", 2, 300, 150, false}},
			[]int{500, 600}, []uint64{600, 450}},
		{"two sets under one shim", []set{{500, "tester", 1, 300, 150, false}, {520, "tester", 1, 400, 200, false}},
			[]int{520, 500}, []uint64{600, 450}},
		{"equal sizes, the lower warm-up's pid first", []set{{520, "tester", 1, 300, 200, false}, {510, "tester", 1, 250, 250, false}},
			[]int{510, 520}, []uint64{500, 500}},
		{"three sets", []set{{540, "tester", 1, 300, 150, false}, {500, "tester", 1, 500, 200, false}, {520, "tester", 1, 400, 200, false}},
			[]int{500, 520, 540}, []uint64{700, 600, 450}},
		{"by whole size, not by the fork discount", []set{{500, "tester", 1, 300, 300, true}, {600, "tester", 1, 350, 200, false}},
			[]int{500, 600}, []uint64{600, 550}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := newFakePod(t)
			pod.add(agent(2 * gib))
			classes := &warmUpClasses{classes: map[int]Class{100: {Role: "tester", Protected: true}}}
			for _, s := range tc.sets {
				leader := warmUpProcess(s.leader, s.ppid, s.leaderMiB*mib)
				child := warmUpProcess(s.leader+1, s.leader, s.childMiB*mib)
				if s.fork {
					child.args = leader.args
				}
				pod.add(leader, child)
				classes.set(s.leader, Class{Role: s.role, WarmUp: s.leader})
				classes.set(s.leader+1, Class{Role: s.role, WarmUp: s.leader})
			}
			pod.add(stepCommand(320, 100*mib))
			h := newIssueHarness(t, pod, classes.classify)
			h.signal.onKill = exitFreeing(pod, 0)
			r := &warmUpRig{pod: pod, h: h, classes: classes}
			r.read(3100)
			r.read(3200)
			var want []warmUpEnded
			var signalled []int
			for i, leader := range tc.ends {
				// Each decision's reading is below the one before, a fall, and at the mark.
				r.read(3520 - uint64(i)*10)
				sizes := sizesReading
				if i == 0 {
					sizes = sizesBand
				}
				want = append(want, batch(sizes, setOf(tc.sizes[i]), ruleWarmUp, []int{leader, leader + 1}, ruleWarmUp)...)
				signalled = append(signalled, leader, leader+1)
				requireSignals(t, h, signalled...)
				requireLines(t, h, 0, want)
			}
			requireReports(t, h)
		})
	}

	t.Run("a second set that grew, at an urgent reading, by the urgent rule beside the first", func(t *testing.T) {
		grows := warmUpProcess(601, 600, 100*mib)
		r := newWarmUpRig(t, true, map[int]int{500: 500, 501: 500, 600: 600, 601: 600},
			warmUpProcess(500, 1, 400*mib), warmUpProcess(501, 500, 200*mib), warmUpProcess(600, 2, 150*mib), grows,
			stepCommand(301, 100*mib))
		r.read(3100)
		r.pod.resize(&grows, 120*mib)
		r.read(3200)
		r.pod.resize(&grows, 140*mib)
		r.read(3800)
		requireLines(t, r.h, 0, append(batch(sizesReread, setOf(600), ruleWarmUp, []int{500, 501}, ruleWarmUp),
			warmUpEnded{pid: 601, rule: ruleUrgent, sizes: sizesReread, warmUp: setOf(600), first: "no"}))
		requireReports(t, r.h)
	})
}

// Verification v6's two-set case: two steady warm-up sets that hold the floor, every reading below
// the urgent share; the larger ends at the reading at the mark; a role's agent, whose role's
// acknowledgement carries AgentKills, then grows by more than the floor over the wait, so the
// reading never falls; at the reading the wait passes at, the give-up ends that agent by
// rule=agent, and the second set gets no signal (the give-up is unchanged).
func TestMemoryGuardGiveUpKeepsSecondWarmUpAndEndsGrownAgent(t *testing.T) {
	requireGaveUpToTheAgent(t, giveUpBesideTwoSets(t))
}

// Every ended line names the largest warm-up set among the decision's processes, by their whole
// sizes, whether or not it holds the floor (warm_up), `none` where none of them is of a set, and
// whether it is the decision's first kill (first): each decision has its own first, also at a
// reading of the same bytes as the decision before; and a killed process that lingers is no part
// of a later decision's set.
func TestMemoryGuardWarmUpDecisionLines(t *testing.T) {
	underTheFloor := func(t *testing.T, marked bool) *warmUpRig {
		grower := stepCommand(300, 200*mib)
		r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500},
			warmUpProcess(500, 1, 200*mib), warmUpProcess(501, 500, 100*mib), grower, stepCommand(301, 100*mib))
		r.read(3100)
		r.pod.resize(&grower, 220*mib)
		r.read(3200)
		r.read(3500)
		return r
	}
	t.Run("a set under the floor: its size, and today's order", func(t *testing.T) {
		r := underTheFloor(t, true)
		requireLines(t, r.h, 0, batch(sizesBand, setOf(300), ruleGrew, []int{300}, ""))
		requireReports(t, r.h, 300)
	})
	t.Run("no set", func(t *testing.T) {
		r := underTheFloor(t, false)
		requireLines(t, r.h, 0, batch(sizesBand, warmUpNone, ruleGrew, []int{300}, ""))
	})
	t.Run("the first end of an urgent reading and the later ones", func(t *testing.T) {
		pod, h, grow, _ := urgentBand(t, nil)
		grow()
		pod.setAnon(3800 * mib)
		h.tick()
		requireLines(t, h, 0, append(batch(sizesReread, warmUpNone, ruleGrew, []int{302}, ""),
			beside(sizesReread, warmUpNone, ruleUrgent, 301, 300)...))
	})
	t.Run("two decisions at the same reading, each with its first", func(t *testing.T) {
		grower, next := stepCommand(300, 200*mib), stepCommand(301, 200*mib)
		r := newWarmUpRig(t, true, nil, grower, next, stepCommand(302, 300*mib))
		r.read(3100)
		r.pod.resize(&grower, 220*mib)
		r.read(3200)
		r.read(3500)
		r.pod.resize(&next, 250*mib)
		r.read(3500)
		requireLines(t, r.h, 0, []warmUpEnded{
			{pid: 300, rule: ruleGrew, sizes: sizesBand, warmUp: warmUpNone, first: "yes"},
			{pid: 301, rule: ruleGrew, sizes: sizesReading, warmUp: warmUpNone, first: "yes"},
		})
		for _, line := range r.h.log.with("ended ") {
			if !strings.Contains(line, " reading="+strconv.FormatUint(3500*mib, 10)+" ") {
				t.Fatalf("the ended line %q is at another reading than 3500 MiB", line)
			}
		}
	})
	t.Run("a lingering kill is no part of a later decision's set", func(t *testing.T) {
		later := stepCommand(300, 350*mib)
		r := newWarmUpRig(t, true, map[int]int{500: 500, 501: 500, 502: 500},
			warmUpProcess(500, 1, 400*mib), warmUpProcess(501, 500, 100*mib), later)
		exit := exitFreeing(r.pod, 0)
		r.h.signal.onKill = func(pid int) bool { return pid != 500 && exit(pid) }
		r.read(3100)
		r.read(3200)
		r.read(3500)
		requireLines(t, r.h, 0, batch(sizesBand, setOf(500), ruleWarmUp, []int{500, 501}, ruleWarmUp))
		// The warm-up lingers and starts a child of 60 MiB; pid 300 grows since the kill.
		r.pod.add(warmUpProcess(502, 500, 60*mib))
		r.pod.resize(&later, 400*mib)
		r.read(3500)
		requireSignals(t, r.h, 500, 501)
		r.h.tickAfter(harnessStart.Wait)
		requireLines(t, r.h, 2, []warmUpEnded{{pid: 502, rule: ruleNew, sizes: sizesReading, warmUp: setOf(60), first: "yes"}})
	})
}

// With no warm-up set, with one whose processes hold one byte less than the floor, and with one
// whose processes hold nothing, the guard ends what it ends with no set marked, in the same order
// and by the same rules: a grower first and another by the urgent rule at an urgent reading at the
// mark, and the largest after a fall, until what it may end holds less than the floor and it gives
// the rise up. At a limit of 4000 MiB and ten bytes, the floor is 400 MiB and one byte, its mark
// 3400 MiB and its urgent share 3700 MiB, each a few bytes more.
func TestMemoryGuardKeepsOrderWithoutAQualifyingWarmUp(t *testing.T) {
	run := func(t *testing.T, marked bool, leader, child uint64, childGrows bool) *harness {
		t.Helper()
		member, grower := warmUpProcess(501, 500, child), stepCommand(300, 200*mib)
		r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500},
			warmUpProcess(500, 1, leader), member, grower, stepCommand(301, 250*mib))
		r.pod.setLimit(strconv.FormatUint(stepLimit+10, 10))
		r.read(3050)
		// Pid 300 grows 20 MiB at each reading, and pid 501, where it grows, 10 MiB: the set's 400
		// MiB at the reading at the mark are the warm-up's 280 and the child's 120 that the mark
		// reads again.
		r.pod.resize(&grower, 220*mib)
		if childGrows {
			r.pod.resize(&member, child+10*mib)
		}
		r.read(3100)
		r.pod.resize(&grower, 240*mib)
		if childGrows {
			r.pod.resize(&member, child+20*mib)
		}
		r.read(3750)
		r.read(3720)
		r.read(3690)
		return r.h
	}
	for _, tc := range []struct {
		name          string
		marked        bool
		leader, child uint64
		childGrows    bool
		// want are the ended lines, their warm_up apart, each the first of its decision but the
		// urgent rule's, and warmUps each one's warm_up.
		want    []warmUpEnded
		warmUps []string
	}{
		{"no warm-up", false, 280 * mib, 100 * mib, true, []warmUpEnded{
			{pid: 300, rule: ruleGrew, sizes: sizesReread, first: "yes"},
			{pid: 501, rule: ruleUrgent, sizes: sizesReread, first: "no"},
			{pid: 500, rule: ruleLargest, sizes: sizesReading, first: "yes"},
		}, []string{warmUpNone, warmUpNone, warmUpNone}},
		{"a set of one byte less than the floor", true, 280 * mib, 100 * mib, true, []warmUpEnded{
			{pid: 300, rule: ruleGrew, sizes: sizesReread, first: "yes"},
			{pid: 501, rule: ruleUrgent, sizes: sizesReread, first: "no"},
			{pid: 500, rule: ruleLargest, sizes: sizesReading, first: "yes"},
		}, []string{setOf(400), setOf(400), setOf(280)}},
		{"a set of nothing", true, 0, 0, false, []warmUpEnded{
			{pid: 300, rule: ruleGrew, sizes: sizesReread, first: "yes"},
		}, []string{"0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := run(t, tc.marked, tc.leader, tc.child, tc.childGrows)
			want := slices.Clone(tc.want)
			for i := range want {
				want[i].warmUp = tc.warmUps[i]
			}
			requireLines(t, h, 0, want)
			if tc.marked {
				control := run(t, false, tc.leader, tc.child, tc.childGrows)
				for i := range want {
					want[i].warmUp = warmUpNone
				}
				requireLines(t, control, 0, want)
			}
			if stopped := h.log.with("stopped "); len(stopped) != 1 {
				t.Fatalf("the stopped lines are %q, want the one give-up of what holds less than the floor", stopped)
			}
		})
	}
}

// The guard hands its sink no report of the kill of a process of a warm-up set, whatever rule ended
// it, and still writes its line; the kill of any other process, at the same decision or another,
// reports as before. Where the row's set holds less than the floor, the ordinary order decides, and
// a control run of the same pod with no set marked signals the same processes and reports each, the
// set's among them. A process of a set keeps its mark across a reading that cannot read its stat,
// and a process that takes its pid in the meantime has none.
func TestMemoryGuardSuppressesWarmUpReportsForEveryRule(t *testing.T) {
	// The held-urgent-early decision-path case checks the selected warm-up batch and its descendants.
	t.Run("urgent: a process of another set beside the selected one", func(t *testing.T) {
		grows, command := warmUpProcess(601, 600, 100*mib), stepCommand(300, 200*mib)
		r := newWarmUpRig(t, true, map[int]int{500: 500, 501: 500, 600: 600, 601: 600},
			warmUpProcess(500, 1, 400*mib), warmUpProcess(501, 500, 200*mib), warmUpProcess(600, 2, 150*mib), grows,
			command, stepCommand(301, 100*mib))
		r.read(3100)
		r.pod.resize(&grows, 120*mib)
		r.pod.resize(&command, 210*mib)
		r.read(3200)
		r.pod.resize(&grows, 140*mib)
		r.pod.resize(&command, 220*mib)
		r.read(3800)
		requireLines(t, r.h, 0, append(batch(sizesReread, setOf(600), ruleWarmUp, []int{500, 501}, ruleWarmUp),
			warmUpEnded{pid: 601, rule: ruleUrgent, sizes: sizesReread, warmUp: setOf(600), first: "no"},
			warmUpEnded{pid: 300, rule: ruleUrgent, sizes: sizesReread, warmUp: setOf(600), first: "no"}))
		requireReports(t, r.h, 300)
	})

	for _, tc := range []struct {
		name string
		// run drives the row's pod, its set marked where marked is set, and answers its guard.
		run func(t *testing.T, marked bool) *harness
		// signals are the processes the row ends, in order; victim is the one of the set, which
		// it ends by rule.
		signals []int
		victim  int
		rule    string
	}{
		{"grew: a process of a set under the floor that grew the most", func(t *testing.T, marked bool) *harness {
			member, command := warmUpProcess(501, 500, 100*mib), stepCommand(300, 200*mib)
			r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500},
				warmUpProcess(500, 1, 200*mib), member, command, stepCommand(301, 300*mib))
			r.read(3100)
			r.pod.resize(&member, 130*mib)
			r.pod.resize(&command, 210*mib)
			r.read(3200)
			r.pod.resize(&member, 160*mib)
			r.pod.resize(&command, 220*mib)
			r.read(3800)
			return r.h
		}, []int{501, 300}, 501, ruleGrew},
		{"new: a process of a set started since the band's last reading", func(t *testing.T, marked bool) *harness {
			r := newWarmUpRig(t, marked, map[int]int{500: 500, 502: 500}, warmUpProcess(500, 1, 100*mib), stepCommand(301, 350*mib))
			r.read(3100)
			r.read(3200)
			r.pod.add(warmUpProcess(502, 500, 250*mib), stepCommand(311, 100*mib))
			r.read(3800)
			return r.h
		}, []int{502, 311}, 502, ruleNew},
		{"grew-since-kill: a process of a set that grew since the stay's first kill", func(t *testing.T, marked bool) *harness {
			member := warmUpProcess(501, 500, 200*mib)
			r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500},
				stepCommand(700, 900*mib), warmUpProcess(500, 1, 100*mib), member, stepCommand(301, 150*mib))
			r.read(3100)
			r.read(3200)
			r.read(3500)
			r.pod.resize(&member, 264*mib)
			r.h.tickAfter(growthWindow)
			return r.h
		}, []int{700, 501}, 501, ruleGrewSinceKill},
		{"largest: the largest process, of a set under the floor", func(t *testing.T, marked bool) *harness {
			r := newWarmUpRig(t, marked, map[int]int{500: 500},
				warmUpProcess(500, 1, 350*mib), stepCommand(301, 300*mib), stepCommand(302, 200*mib))
			r.read(3100)
			r.read(3200)
			r.read(3500)
			r.read(3490)
			return r.h
		}, []int{500, 301}, 500, ruleLargest},
		{"urgent-known: the sweep of the reads again ends a process of a set grown since the kill", func(t *testing.T, marked bool) *harness {
			grower, member := stepCommand(300, 300*mib), warmUpProcess(501, 500, 200*mib)
			r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500},
				stepCommand(700, 900*mib), grower, member, warmUpProcess(500, 1, 100*mib), stepCommand(301, 150*mib))
			r.read(3100)
			r.read(3200)
			r.read(3500)
			r.pod.resize(&grower, 350*mib)
			r.pod.resize(&member, 250*mib)
			r.read(3800)
			return r.h
		}, []int{700, 300, 501}, 501, ruleUrgent},
		{"urgent-read-on: the read-on after the first kill ends a process of a set it finds", func(t *testing.T, marked bool) *harness {
			r := newWarmUpRig(t, marked, map[int]int{500: 500, 502: 500}, warmUpProcess(500, 1, 100*mib), stepCommand(301, 350*mib))
			_, perRead := slowMark(r.h)
			r.read(3100)
			r.read(3200)
			r.pod.add(warmUpProcess(502, 500, 200*mib), stepCommand(811, 150*mib))
			perRead.Store(int64(60 * time.Millisecond))
			r.read(3800)
			return r.h
		}, []int{811, 502}, 502, ruleUrgent},
		{"since-stop: a process of a set that grew by the step after a give-up", func(t *testing.T, marked bool) *harness {
			pod := newFakePod(t)
			member := warmUpProcess(500, 1, 100*mib)
			pod.add(agent(3*gib), member, stepCommand(300, 150*mib))
			h := afterGiveUp(t, pod, newWarmUpClasses(marked, map[int]int{500: 500}).classify, nil)
			pod.resize(&member, 145*mib)
			readAndTick(h, 3500*mib+oneStep)
			return h
		}, []int{500}, 500, ruleSinceStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.run(t, true)
			control := tc.run(t, false)
			requireSignals(t, control, tc.signals...)
			requireSignals(t, h, tc.signals...)
			var ended []warmUpEnded
			for _, e := range warmUpEndedLines(h) {
				if e.pid == tc.victim {
					ended = append(ended, e)
				}
			}
			if len(ended) != 1 || ended[0].rule != tc.rule {
				t.Fatalf("the ended lines of pid %d are %+v, want one of rule=%s", tc.victim, ended, tc.rule)
			}
			var want []int
			for _, k := range control.killed() {
				if k.PID != tc.victim {
					want = append(want, k.PID)
				}
			}
			requireReports(t, h, want...)
			if len(want) == len(control.killed()) {
				t.Fatalf("the control reported %v, want pid %d among them", control.killed(), tc.victim)
			}
		})
	}

	t.Run("a process of a set that outlives its warm-up, ended later by today's order", func(t *testing.T) {
		leader, grower := warmUpProcess(500, 1, 100*mib), stepCommand(300, 200*mib)
		child := warmUpProcess(501, 500, 250*mib)
		r := newWarmUpRig(t, true, map[int]int{500: 500, 501: 500}, leader, child, grower, stepCommand(301, 200*mib))
		r.read(3100)
		r.pod.resize(&grower, 230*mib)
		r.pod.resize(&leader, 110*mib)
		r.read(3200)
		r.pod.resize(&grower, 260*mib)
		r.pod.resize(&leader, 120*mib)
		r.read(3800)
		// The urgent rule ends the warm-up alone beside the grower: its set holds less than the
		// floor.
		requireLines(t, r.h, 0, []warmUpEnded{
			{pid: 300, rule: ruleGrew, sizes: sizesReread, warmUp: setOf(370), first: "yes"},
			{pid: 500, rule: ruleUrgent, sizes: sizesReread, warmUp: setOf(370), first: "no"},
		})
		// Its child is reparented, and the next classification marks it no more.
		r.classes.set(501, Class{Role: "tester"})
		child.ppid = 1
		r.pod.add(child)
		r.read(3790)
		requireLines(t, r.h, 2, []warmUpEnded{{pid: 501, rule: ruleLargest, sizes: sizesReading, warmUp: warmUpNone, first: "yes"}})
		requireReports(t, r.h, 300)
	})

	// The warm-up of a set under the floor, pid 500 of 400 MiB with its child pid 501, ends first
	// by the ordinary order at the reading at the mark, and its child passes to a reaper: the next
	// classification marks it no more. At the next reading the stat of pid 501 cannot be read, so
	// the scan counts the pid unread and lists no process under it, though nothing signalled its
	// exit. At the reading after, which has fallen, pid 501 reads again as after names it, and
	// the ordinary order ends it as new to the stay.
	unreadThenRead := func(t *testing.T, marked bool, after fakeProcess) *harness {
		t.Helper()
		r := newWarmUpRig(t, marked, map[int]int{500: 500, 501: 500}, warmUpProcess(500, 1, 300*mib),
			warmUpProcess(501, 500, 100*mib), stepCommand(301, 250*mib), stepCommand(302, 200*mib))
		r.read(3500)
		requireSignals(t, r.h, 500)
		r.classes.set(501, Class{Role: "tester"})
		garbleStat(r.pod, 501)
		r.read(3500)
		requireSignals(t, r.h, 500)
		if unread := r.h.log.with("unread pid=501 "); len(unread) != 1 {
			t.Fatalf("the unread lines of pid 501 are %q, want the one of the reading that could not read its stat", unread)
		}
		r.pod.add(after)
		r.read(3490)
		requireSignals(t, r.h, 500, 501)
		return r.h
	}
	t.Run("a process of a set whose stat could not be read at a reading, ended later by today's order", func(t *testing.T) {
		child := warmUpProcess(501, 1, 100*mib)
		h := unreadThenRead(t, true, child)
		requireLines(t, h, 0, []warmUpEnded{
			{pid: 500, rule: ruleNew, sizes: sizesReading, warmUp: setOf(400), first: "yes"},
			{pid: 501, rule: ruleNew, sizes: sizesReading, warmUp: warmUpNone, first: "yes"},
		})
		requireReports(t, h)
		requireReports(t, unreadThenRead(t, false, child), 500, 501)
	})
	t.Run("a process that took the pid of a set's process whose stat could not be read reports its kill", func(t *testing.T) {
		h := unreadThenRead(t, true, fakeProcess{pid: 501, ppid: 100, start: 9999, args: []string{"python3", "reused.py"}, anon: 100 * mib})
		requireLines(t, h, 1, []warmUpEnded{{pid: 501, rule: ruleNew, sizes: sizesReading, warmUp: warmUpNone, first: "yes"}})
		requireReports(t, h, 501)
	})
}
