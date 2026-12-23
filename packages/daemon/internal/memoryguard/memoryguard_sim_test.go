package memoryguard

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestMemoryGuardKeepsTheRulesOfR1WhereGrowersStepAtRandomInstants(t *testing.T) {
	var mu sync.Mutex
	failed := map[string][]uint64{}
	ran, orphaned := 0, 0
	t.Cleanup(func() {
		for _, key := range slices.Sorted(maps.Keys(failed)) {
			slices.Sort(failed[key])
			t.Logf("%s: %d seeds %v", key, len(failed[key]), failed[key])
		}
		t.Logf("the guard ended the probe's parent while its sleeping forks lived in %d of %d seeds", orphaned, ran)
		if ran == simSeeds+simBurstSeeds && orphaned == 0 {
			t.Errorf("no seed ended the probe's parent while its sleeping forks lived, so rule orphan checked nothing")
		}
	})
	for seed := uint64(1); seed <= simSeeds+simBurstSeeds; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			run := newSimRun(t, seed).run()
			found := run.check()
			mu.Lock()
			ran++
			if run.orphaned() {
				orphaned++
			}
			for _, f := range found {
				key := "rule " + f.rule + ", case " + f.cause
				if seeds := failed[key]; len(seeds) == 0 || seeds[len(seeds)-1] != seed {
					failed[key] = append(seeds, seed)
				}
			}
			mu.Unlock()
			for i, f := range found {
				if i == simFailuresShown {
					t.Errorf("seed %d: %d more failures", seed, len(found)-i)
					break
				}
				t.Errorf("seed %d: %s", seed, f)
			}
		})
	}
}

const (
	simSeeds         = 200
	simBurstSeeds    = 100
	simReadings      = 40
	simFailuresShown = 3
	simAgent         = gib
	simGrowerBase    = 9 * mib
)

const (
	simIdentityCost = time.Millisecond
	simKillCost     = time.Millisecond
	simCounterCost  = 3 * time.Millisecond
)

type simProcess struct {
	fp                   fakeProcess
	grower               bool
	born                 bool
	forkAt               time.Duration
	forked, execd, alive bool
}

const (
	simFork = iota
	simExec
	simStepStart
	simStepEnd
	simStart
	simRise
)

type simEvent struct {
	at   time.Duration
	pid  int
	kind int
	by   uint64
}

type simReading struct {
	now, end time.Duration
	reading  uint64
	size     map[int]uint64
	stopped  bool
}

type simRead struct {
	pid, reading int
	at           time.Duration
	ok, own      bool
	size         uint64
}

type simKill struct {
	pid, reading int
	at           time.Duration
	rule         string
}

type simFailure struct {
	rule, cause, what string
}

func (f simFailure) String() string {
	return fmt.Sprintf("rule %s, case %s: %s", f.rule, f.cause, f.what)
}

type simRun struct {
	t          *testing.T
	seed       uint64
	rng        *rand.Rand
	pod        *fakePod
	h          *harness
	procs      map[int]*simProcess
	events     []simEvent
	next       int
	deferred   []simEvent
	lastFork   time.Duration
	rest       uint64
	readCost   time.Duration
	vt         time.Duration
	readings   []simReading
	reads      []simRead
	kills      []simKill
	late       []simEvent
	parentFull time.Duration
	byPID      map[int][]simRead
}

var (
	simBlockHolders = []int{700, 701, 702, 703}
	simGrowers      = []int{800, 801, 802, 803, 804, 805}
	simEndable      = slices.Concat(simBlockHolders, simGrowers)
)

func newSimRun(t *testing.T, seed uint64) *simRun {
	t.Helper()
	s := &simRun{t: t, seed: seed, rng: rand.New(rand.NewPCG(seed, 0x6c61746570)), procs: map[int]*simProcess{}}
	mark := share(podLimit, harnessStart.ActPercent)
	s.rest = mark - simAgent - latepoolBlock - (5+s.rng.Uint64N(56))*mib
	s.readCost = s.uniform(2*time.Millisecond, 8*time.Millisecond)
	s.pod = newFakePod(t)
	omp := agent(simAgent)
	s.procs[omp.pid] = &simProcess{fp: omp, alive: true, execd: true}
	s.pod.add(omp)
	for i, pid := range simBlockHolders {
		fp := fakeProcess{pid: pid, ppid: 700, start: uint64(5000 + 100*i), exe: "/usr/bin/python3.13", args: latepoolArgs, anon: latepoolBlock}
		if i == 0 {
			fp.ppid = 100
		}
		s.procs[pid] = &simProcess{fp: fp, alive: true, execd: true}
		s.pod.add(fp)
	}
	if seed > simSeeds {
		s.planBurst(seed)
	} else {
		s.schedule()
		s.planLate(seed)
		s.planRise(seed)
	}
	s.pod.setAnon(s.total())
	s.h = newHarness(t, s.pod, protect("tester", 100))
	s.h.g.smapsRead = func(pid int) {
		s.op(s.readCost)
		r := simRead{pid: pid, reading: len(s.readings) - 1, at: s.vt}
		if p := s.procs[pid]; p != nil {
			r.ok, r.own, r.size = p.alive && !p.fp.unreadableSmaps, !p.grower || p.execd, p.fp.anon
		}
		s.reads = append(s.reads, r)
	}
	s.h.g.identityRead = func(int) { s.op(simIdentityCost) }
	s.h.g.counterRead = func() { s.op(simCounterCost) }
	s.h.signal.onKill = func(pid int) bool {
		s.op(simKillCost)
		s.kills = append(s.kills, simKill{pid: pid, reading: len(s.readings) - 1, at: s.vt})
		if p := s.procs[pid]; p != nil && p.alive {
			p.alive = false
			s.pod.remove(pid)
		}
		if len(s.kills) == 1 {
			s.startLate(s.vt)
		}
		return true
	}
	return s
}

func (s *simRun) schedule() {
	forks := make([]time.Duration, len(simGrowers))
	for i := range forks {
		forks[i] = 400*time.Millisecond + s.uniform(0, 300*time.Millisecond)
	}
	slices.Sort(forks)
	s.lastFork = forks[len(forks)-1]
	for i, fork := range forks {
		pid := simGrowers[i]
		s.procs[pid] = &simProcess{
			fp:     fakeProcess{pid: pid, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: latepoolArgs},
			grower: true,
		}
		exec := fork + s.uniform(time.Millisecond, 120*time.Millisecond)
		s.events = append(s.events, simEvent{at: fork, pid: pid, kind: simFork}, simEvent{at: exec, pid: pid, kind: simExec})
		s.events = appendSteps(s.events, s.rng, pid, exec, s.uniform(20*time.Millisecond, 200*time.Millisecond))
	}
	slices.SortStableFunc(s.events, func(x, y simEvent) int { return cmp.Compare(x.at, y.at) })
}

func (s *simRun) planLate(seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x6c617465))
	if rng.IntN(2) == 0 {
		return
	}
	late := simGrowers[len(simGrowers)-2-rng.IntN(4):]
	s.events = slices.DeleteFunc(s.events, func(e simEvent) bool { return slices.Contains(late, e.pid) })
	s.lastFork = 0
	for _, e := range s.events {
		if e.kind == simFork {
			s.lastFork = max(s.lastFork, e.at)
		}
	}
	starts := make([]time.Duration, len(late))
	for j := range starts {
		if rng.IntN(2) == 0 {
			starts[j] = uniformIn(rng, time.Millisecond, 150*time.Millisecond)
		}
	}
	slices.Sort(starts)
	for j, pid := range late {
		p, start := s.procs[pid], starts[j]
		p.fp.args, p.fp.anon = growArgs, simGrowerBase
		s.late = append(s.late, simEvent{at: start, pid: pid, kind: simStart})
		s.late = appendSteps(s.late, rng, pid, start, uniformIn(rng, 250*time.Millisecond, 500*time.Millisecond))
	}
}

func (s *simRun) startLate(at time.Duration) {
	from := max(at, s.lastFork)
	for _, e := range s.late {
		e.at += from
		if e.kind == simStart {
			s.lastFork = max(s.lastFork, e.at)
		}
		s.events = append(s.events, e)
	}
	s.late = nil
	slices.SortStableFunc(s.events[s.next:], func(x, y simEvent) int { return cmp.Compare(x.at, y.at) })
	s.apply(s.vt, false)
}

func (s *simRun) planRise(seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x6f727068))
	if rng.IntN(4) != 0 {
		return
	}
	below := share(podLimit, harnessStart.ActPercent) - simAgent - latepoolBlock - s.rest
	at := time.Duration(rng.Int64N(int64(300 * time.Millisecond)))
	s.late = append(s.late, simEvent{at: at, pid: 100, kind: simRise, by: below + (1+rng.Uint64N(30))*mib})
}

func (s *simRun) planBurst(seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x6275727374))
	below := 40 + rng.Uint64N(221)
	fill := 3 * (20 + rng.Uint64N((400-below)/3-19)) * mib
	s.rest = share(podLimit, harnessStart.ActPercent) - simAgent - latepoolBlock - below*mib
	parent := s.procs[simBlockHolders[0]]
	parent.fp.anon = latepoolBlock - fill
	s.pod.add(parent.fp)
	fills := make([]time.Duration, 3)
	for i := range fills {
		fills[i] = uniformIn(rng, 30*time.Millisecond, 400*time.Millisecond)
	}
	slices.Sort(fills)
	for _, at := range fills {
		s.events = append(s.events, simEvent{at: at, pid: parent.fp.pid, kind: simStepEnd, by: fill / 3})
	}
	s.parentFull = fills[len(fills)-1]
	forks := make([]time.Duration, len(simBlockHolders)-1)
	for i := range forks {
		forks[i] = s.parentFull + uniformIn(rng, 50*time.Millisecond, 400*time.Millisecond)
	}
	slices.Sort(forks)
	for i, pid := range simBlockHolders[1:] {
		p := s.procs[pid]
		p.alive, p.born = false, true
		s.pod.remove(pid)
		s.events = append(s.events, simEvent{at: forks[i], pid: pid, kind: simFork})
	}
	burst := forks[len(forks)-1] + uniformIn(rng, 200*time.Millisecond, 700*time.Millisecond)
	first, last := 5*time.Millisecond, 40*time.Millisecond
	if rng.IntN(2) == 0 {
		first, last = 150*time.Millisecond, 350*time.Millisecond
	}
	starts := make([]time.Duration, len(simGrowers))
	for i := range starts {
		starts[i] = burst + uniformIn(rng, 0, 20*time.Millisecond)
	}
	slices.Sort(starts)
	for i, pid := range simGrowers {
		s.procs[pid] = &simProcess{
			fp:     fakeProcess{pid: pid, ppid: 700, start: uint64(6000 + i), exe: "/usr/bin/python3.13", args: growArgs, anon: simGrowerBase},
			grower: true,
		}
		s.events = append(s.events, simEvent{at: starts[i], pid: pid, kind: simStart})
		s.events = appendBurstSteps(s.events, rng, pid, starts[i], starts[i]+uniformIn(rng, first, last))
	}
	s.lastFork = starts[len(starts)-1]
	slices.SortStableFunc(s.events, func(x, y simEvent) int { return cmp.Compare(x.at, y.at) })
}

func appendBurstSteps(events []simEvent, rng *rand.Rand, pid int, from, first time.Duration) []simEvent {
	for at := first; at < 8*time.Second; at += 250*time.Millisecond + uniformIn(rng, 20*time.Millisecond, 200*time.Millisecond) {
		start := max(from, at-uniformIn(rng, time.Millisecond, 30*time.Millisecond))
		events = append(events, simEvent{at: start, pid: pid, kind: simStepStart}, simEvent{at: at, pid: pid, kind: simStepEnd, by: 64 * mib})
	}
	return events
}

func (s *simRun) uniform(lo, hi time.Duration) time.Duration { return uniformIn(s.rng, lo, hi) }

func uniformIn(rng *rand.Rand, lo, hi time.Duration) time.Duration {
	return lo + time.Duration(rng.Int64N(int64(hi-lo)))
}

func appendSteps(events []simEvent, rng *rand.Rand, pid int, from, firstGap time.Duration) []simEvent {
	for at := from + firstGap; at < 8*time.Second; at += uniformIn(rng, 60*time.Millisecond, 500*time.Millisecond) {
		start := max(from, at-uniformIn(rng, time.Millisecond, 30*time.Millisecond))
		by := (8 + rng.Uint64N(5)) * mib
		events = append(events, simEvent{at: start, pid: pid, kind: simStepStart}, simEvent{at: at, pid: pid, kind: simStepEnd, by: by})
	}
	return events
}

func (s *simRun) op(d time.Duration) {
	s.vt += d
	s.apply(s.vt, false)
}

func (s *simRun) apply(upTo time.Duration, between bool) {
	if between {
		for _, e := range s.deferred {
			s.change(e)
		}
		s.deferred = s.deferred[:0]
	}
	for ; s.next < len(s.events) && s.events[s.next].at <= upTo; s.next++ {
		e := s.events[s.next]
		if !between && (e.kind == simExec || slices.ContainsFunc(s.deferred, func(d simEvent) bool { return d.pid == e.pid })) {
			s.deferred = append(s.deferred, e)
			continue
		}
		s.change(e)
	}
}

func (s *simRun) change(e simEvent) {
	p := s.procs[e.pid]
	switch {
	case e.kind == simFork && s.procs[700].alive:
		p.forked, p.forkAt, p.alive, p.fp.anon = true, e.at, true, latepoolBlock
		s.pod.add(p.fp)
	case e.kind == simStart && s.procs[700].alive:
		p.forked, p.execd, p.forkAt, p.alive = true, true, e.at, true
		s.pod.add(p.fp)
	case e.kind == simFork || e.kind == simStart || !p.alive:
	case e.kind == simRise:
		p.fp.anon += e.by
	case e.kind == simExec:
		p.execd = true
		p.fp.args, p.fp.anon = growArgs, simGrowerBase
		s.pod.add(p.fp)
	case e.kind == simStepStart:
		p.fp.unreadableSmaps = true
		smaps := s.h.g.smapsPath(p.fp.pid)
		if err := os.Remove(smaps); err != nil {
			s.t.Fatal(err)
		}
		if err := os.Mkdir(smaps, 0o755); err != nil {
			s.t.Fatal(err)
		}
	case e.kind == simStepEnd:
		p.fp.unreadableSmaps = false
		p.fp.anon += e.by
		smaps := s.h.g.smapsPath(p.fp.pid)
		if err := os.Remove(smaps); err != nil {
			s.t.Fatal(err)
		}
		s.pod.writeWhole(smaps, smapsOf(p.fp))
	}
}

func (s *simRun) total() uint64 {
	total := s.procs[100].fp.anon + s.rest
	var block uint64
	for _, pid := range simBlockHolders {
		if p := s.procs[pid]; p.alive {
			block = max(block, p.fp.anon)
		}
	}
	total += block
	for _, pid := range simGrowers {
		if p := s.procs[pid]; p.alive && p.execd {
			total += p.fp.anon
		}
	}
	return total
}

func (s *simRun) lateBy() time.Duration {
	switch f := s.rng.Float64(); {
	case f < 0.7:
		return s.uniform(0, 10*time.Millisecond)
	case f < 0.9:
		return s.uniform(10*time.Millisecond, 60*time.Millisecond)
	}
	return s.uniform(60*time.Millisecond, 220*time.Millisecond)
}

func (s *simRun) snapshot(now time.Duration) {
	s.apply(now-1, true)
	s.vt = max(s.vt, now)
	s.pod.setAnon(s.total())
	r := simReading{now: now, reading: s.pod.anon, size: map[int]uint64{}}
	for pid, p := range s.procs {
		if p.alive {
			r.size[pid] = p.fp.anon
		}
	}
	s.readings = append(s.readings, r)
}

func (s *simRun) run() *simRun {
	stopped := 0
	finish := func() {
		r := &s.readings[len(s.readings)-1]
		r.end = s.vt
		if n := len(s.h.log.with("stopped")); n > stopped {
			stopped, r.stopped = n, true
		}
	}
	s.snapshot(0)
	s.h.run()
	finish()
	for after := 0; len(s.readings) < simReadings && after < 3; {
		late := s.lateBy()
		s.snapshot(s.h.clock.Now().Sub(testStart) + s.h.pending.d + late)
		s.h.tickAfter(late)
		finish()
		switch {
		case len(s.killsAt(len(s.readings)-1)) > 0:
			after = 0
		case s.vt > s.lastFork && !slices.ContainsFunc(simGrowers, func(pid int) bool { return s.procs[pid].alive }):
			after++
		}
	}
	s.h.stop()
	s.byPID = map[int][]simRead{}
	for _, r := range s.reads {
		s.byPID[r.pid] = append(s.byPID[r.pid], r)
	}
	reported := s.h.killed()
	if len(reported) != len(s.kills) {
		s.t.Fatalf("seed %d: the guard sent %d kills and reported %d", s.seed, len(s.kills), len(reported))
	}
	for i, k := range reported {
		if k.PID != s.kills[i].pid {
			s.t.Fatalf("seed %d: report %d is of pid %d, the kill of pid %d", s.seed, i, k.PID, s.kills[i].pid)
		}
		s.kills[i].rule = k.Rule
	}
	return s
}

func (s *simRun) killsAt(i int) []simKill {
	var out []simKill
	for _, k := range s.kills {
		if k.reading == i {
			out = append(out, k)
		}
	}
	return out
}

func (s *simRun) readsOf(pid int) []simRead { return s.byPID[pid] }

func (s *simRun) readAt(pid, i int, before time.Duration) (simRead, bool) {
	var last simRead
	found := false
	for _, r := range s.readsOf(pid) {
		if r.reading == i && r.at < before {
			last, found = r, true
		}
	}
	return last, found && last.ok
}

func (s *simRun) kept(pid, i int) (simRead, bool) {
	var last simRead
	found := false
	for _, r := range s.readsOf(pid) {
		if r.reading == i && r.ok {
			last, found = r, true
		}
	}
	return last, found
}

func (s *simRun) aliveAt(pid int, at time.Duration) bool {
	if p := s.procs[pid]; (p.grower || p.born) && (!p.forked || p.forkAt > at) {
		return false
	}
	return !slices.ContainsFunc(s.kills, func(k simKill) bool { return k.pid == pid && k.at <= at })
}

func (s *simRun) asOfKill(pid, k int, fromNothing bool) (size uint64, cause string, ok bool) {
	first := s.killsAt(k)[0].at
	var last, latest, after *simRead
	var decision []simRead
	readBefore := false
	for _, r := range s.readsOf(pid) {
		if r.ok && r.reading <= k {
			latest = &r
		}
		switch {
		case !r.ok:
		case r.reading < k:
			last, readBefore = &r, true
		case r.reading == k && r.at < first:
			readBefore = true
			if r.own {
				decision = append(decision, r)
			}
		case after == nil:
			after = &r
		}
	}
	if !readBefore {
		if fromNothing && after != nil && after.own {
			return 0, "d", true
		}
		return 0, "", false
	}
	if latest == nil || !latest.own {
		return 0, "", false
	}
	switch {
	case last != nil && last.own && len(decision) > 0:
		return s.readings[k].size[pid], "c", true
	case last != nil && last.own:
		return s.readings[k].size[pid], "a", true
	case len(decision) > 0:
		return slices.MinFunc(decision, func(x, y simRead) int { return cmp.Compare(x.size, y.size) }).size, "other", true
	default:
		return 0, "b", true
	}
}

func (s *simRun) grownSince(k, i int, before time.Duration, fromNothing bool) (pid int, grown, read, from uint64, cause string) {
	for _, q := range simEndable {
		if !s.aliveAt(q, before) {
			continue
		}
		r, ok := s.readAt(q, i, before)
		if !ok {
			continue
		}
		base, why, known := s.asOfKill(q, k, fromNothing)
		if !known || r.size < base+growthNoise || r.size-base <= grown {
			continue
		}
		pid, grown, read, from, cause = q, r.size-base, r.size, base, why
		if d, kept := s.readAt(q, k, s.killsAt(k)[0].at); why == "c" && kept && r.size >= d.size+growthNoise {
			cause = "other"
		}
	}
	return pid, grown, read, from, cause
}

func (s *simRun) check() []simFailure {
	d := harnessStart
	mark, band, floor := share(podLimit, d.ActPercent), bandStart(podLimit, d.ActPercent), share(podLimit, d.FloorPercent)
	urgent := urgentShare(podLimit, d.ActPercent)
	var out []simFailure
	phase, stayFirst, rise, stay := armed, -1, -1, -1
	for i, r := range s.readings {
		kills := s.killsAt(i)
		if phase != armed && r.reading < mark {
			phase = armed
		}
		if phase == armed && r.reading < band {
			stay = -1
		} else if stay < 0 && phase != stopped && r.reading >= band {
			stay = i
		}
		acting, held := phase != stopped, phase == armed
		switch {
		case phase == armed && r.reading < band:
			stayFirst = -1
		case phase == armed && len(kills) > 0:
			out = append(out, s.checkFirst(i, kills[0])...)
			phase, rise = waiting, i
			if stayFirst < 0 {
				stayFirst = i
			}
		case phase == waiting && len(kills) > 0:
			rise = i
		case phase == waiting && r.reading >= s.readings[rise].reading:
			var sum uint64
			for _, q := range simEndable {
				if read, ok := s.readAt(q, i, r.end+1); ok && s.aliveAt(q, r.end) {
					sum += read.size
				}
			}
			if sum < floor {
				break
			}
			if pid, grown, read, from, cause := s.grownSince(rise, i, r.end+1, false); pid != 0 {
				k := s.killsAt(rise)[0]
				out = append(out, simFailure{rule: "go-on", cause: cause, what: fmt.Sprintf(
					"at the reading at %s, %d MiB, not fallen below the reading at the kill of pid %d (rule=%s) at %s, %d MiB, the guard ended nothing while pid %d had grown %d MiB since that kill (read %d MiB, %d MiB as of the kill)",
					simMS(r.now), r.reading/mib, k.pid, k.rule, simMS(s.readings[rise].now), s.readings[rise].reading/mib, pid, grown/mib, read/mib, from/mib)})
			}
		}
		if acting && r.reading >= urgent {
			out = append(out, s.checkUrgent(i, stay, stayFirst, held)...)
		}
		if phase == waiting && stayFirst >= 0 && stayFirst < i {
			for _, k := range kills {
				if k.rule != ruleLargest {
					continue
				}
				pid, grown, read, from, cause := s.grownSince(stayFirst, i, k.at, false)
				if pid == 0 && !s.procs[k.pid].grower {
					pid, grown, read, from, cause = s.grownSince(stayFirst, i, k.at, true)
				}
				if pid != 0 {
					first := s.killsAt(stayFirst)[0]
					out = append(out, simFailure{rule: "largest", cause: cause, what: fmt.Sprintf(
						"at the reading at %s, %d MiB, the guard ended pid %d by rule=largest while pid %d had grown %d MiB since the stay's first kill, of pid %d (rule=%s) at %s (read %d MiB, %d MiB as of that kill)",
						simMS(r.now), r.reading/mib, k.pid, pid, grown/mib, first.pid, first.rule, simMS(s.readings[stayFirst].now), read/mib, from/mib)})
				}
			}
		}
		for _, k := range kills {
			if k.rule == ruleGrewSinceKill && slices.Contains(simBlockHolders[1:], k.pid) && !s.aliveAt(simBlockHolders[0], k.at) {
				out = append(out, simFailure{rule: "orphan", cause: "e", what: fmt.Sprintf(
					"at the reading at %s, %d MiB, the guard ended pid %d, a sleeping fork that still ran its parent's program, by rule=grew-since-kill after it had ended its parent, pid %d",
					simMS(r.now), r.reading/mib, k.pid, simBlockHolders[0])})
			}
		}
		if r.stopped {
			phase, stayFirst, stay = stopped, -1, -1
		}
	}
	return out
}

func (s *simRun) checkUrgent(i, stay, stayFirst int, held bool) []simFailure {
	if stay < 0 || i < stay+2 {
		return nil
	}
	r := s.readings[i]
	kills := s.killsAt(i)
	parent := simBlockHolders[0]
	var out []simFailure
	for _, k := range kills {
		if k.rule != ruleUrgent {
			continue
		}
		_, before := s.kept(parent, i-1)
		_, at := s.kept(parent, i)
		switch {
		case slices.Contains(simBlockHolders[1:], k.pid) && s.aliveAt(parent, r.now) && (before || at):
			out = append(out, simFailure{rule: "urgent", cause: "fork", what: fmt.Sprintf(
				"at the reading at %s, %d MiB, the guard ended pid %d, a sleeping fork that ranks at nothing beside its living parent, by rule=urgent",
				simMS(r.now), r.reading/mib, k.pid)})
		case k.pid == parent && s.parentSpared(i, stay, stayFirst):
			out = append(out, simFailure{rule: "urgent", cause: "parent", what: fmt.Sprintf(
				"at the reading at %s, %d MiB, the guard ended pid %d, the probe's parent, flat since %s, before the stay's first kill and the window, and not new to the stay, by rule=urgent",
				simMS(r.now), r.reading/mib, k.pid, simMS(s.parentFull))})
		}
	}
	history := slices.ContainsFunc(simBlockHolders, func(q int) bool {
		for j := i - 2; j <= i; j++ {
			if _, ok := s.kept(q, j); !ok {
				return false
			}
		}
		return true
	})
	if !history {
		return out
	}
	for _, q := range simEndable {
		if !s.aliveAt(q, r.now) || slices.ContainsFunc(kills, func(k simKill) bool { return k.pid == q }) {
			continue
		}
		size, own, ok := s.decided(q, i, held)
		if !ok {
			continue
		}
		p := s.procs[q]
		if p.grower && own && p.forkAt > s.readings[stay].end {
			out = append(out, simFailure{rule: "urgent", cause: "started", what: fmt.Sprintf(
				"at the reading at %s, %d MiB, at or above the urgent share in a stay with history, the guard did not end pid %d, which started at %s, during the stay that began at %s, and holds memory of its own (read %d MiB)",
				simMS(r.now), r.reading/mib, q, simMS(p.forkAt), simMS(s.readings[stay].now), size/mib)})
			continue
		}
		if stayFirst < 0 || stayFirst >= i {
			continue
		}
		if from, _, known := s.asOfKill(q, stayFirst, true); known && size > from+growthNoise {
			first := s.killsAt(stayFirst)[0]
			out = append(out, simFailure{rule: "urgent", cause: "since", what: fmt.Sprintf(
				"at the reading at %s, %d MiB, at or above the urgent share in a stay with history, the guard did not end pid %d, which had grown %d MiB since the stay's first kill, of pid %d (rule=%s) at %s (read %d MiB, %d MiB as of that kill)",
				simMS(r.now), r.reading/mib, q, (size-from)/mib, first.pid, first.rule, simMS(s.readings[stayFirst].now), size/mib, from/mib)})
		}
	}
	return out
}

func (s *simRun) decided(pid, i int, held bool) (size uint64, own, ok bool) {
	atI, before, beforeOK := false, false, false
	size, own = math.MaxUint64, true
	for _, r := range s.readsOf(pid) {
		switch {
		case r.reading == i && !r.ok:
			return 0, false, false
		case r.reading == i:
			atI = true
		case held && r.reading == i-1:
			before = true
			if !r.ok {
				continue
			}
			beforeOK = true
		default:
			continue
		}
		size, own = min(size, r.size), own && r.own
	}
	if !atI || before && !beforeOK {
		return 0, false, false
	}
	return size, own, true
}

func (s *simRun) parentSpared(i, stay, stayFirst int) bool {
	if i < stay+2 {
		return false
	}
	for j := i - 2; j < i; j++ {
		if _, ok := s.kept(simBlockHolders[0], j); !ok {
			return false
		}
	}
	flat := s.readings[i].now - growthWindow
	if stayFirst >= 0 && stayFirst < i {
		flat = min(flat, s.readings[max(stay, stayFirst-1)].now)
	}
	return s.parentFull < flat
}

func (s *simRun) orphaned() bool {
	for _, k := range s.kills {
		if k.pid == simBlockHolders[0] {
			return slices.ContainsFunc(simBlockHolders[1:], func(pid int) bool { return s.aliveAt(pid, k.at) })
		}
	}
	return false
}

func (s *simRun) checkFirst(i int, first simKill) []simFailure {
	grownBy := func(pid int, last simRead) uint64 {
		var most uint64
		for _, end := range []time.Duration{s.readings[i].now, s.readings[last.reading].now} {
			for j := range last.reading {
				if r, ok := s.kept(pid, j); ok && end-s.readings[j].now <= growthWindow {
					if last.size >= r.size+growthNoise {
						most = max(most, last.size-r.size)
					}
					break
				}
			}
		}
		return most
	}
	var grower int
	var grown uint64
	for _, pid := range simEndable {
		if last, ok := s.readAt(pid, i, first.at); ok {
			if g := grownBy(pid, last); g > grown {
				grower, grown = pid, g
			}
		}
	}
	if grower == 0 {
		return nil
	}
	var last simRead
	for _, r := range s.readsOf(first.pid) {
		if r.ok && r.at < first.at {
			last = r
		}
	}
	if grownBy(first.pid, last) > 0 {
		return nil
	}
	return []simFailure{{rule: "first", cause: "other", what: fmt.Sprintf(
		"at the reading at %s, %d MiB, the first kill of the rise ended pid %d (rule=%s), which did not grow over the window, while pid %d grew %d MiB over it",
		simMS(s.readings[i].now), s.readings[i].reading/mib, first.pid, first.rule, grower, grown/mib)}}
}

func simMS(d time.Duration) string { return fmt.Sprintf("+%d ms", d.Milliseconds()) }
