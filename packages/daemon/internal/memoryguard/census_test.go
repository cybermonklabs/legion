package memoryguard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func newCensusOf(pod *fakePod, classify Classifier, clock *fakeClock, log *lineLog) *Census {
	return NewCensus(CensusConfig{Proc: pod.proc, Classify: classify, Clock: clock, Logf: log.logf, Self: fakeSelf})
}

func takeCensus(c *Census) {
	c.take()
	writeQueued(c)
}

func writeQueued(c *Census) {
	for {
		select {
		case line := <-c.lines:
			c.logf("%s", line)
		default:
			return
		}
	}
}

type censusWant struct {
	at                          time.Time
	role                        string
	count, tree                 int
	previousCount, previousTree string
	elapsed, hourMax            time.Duration
	dropped                     int
	root                        int
	name                        string
}

func (w censusWant) line() string {
	role, noRole := w.role, "no"
	if role == "" {
		role, noRole = "-", "yes"
	}
	return fmt.Sprintf(censusLine, stamp(w.at.UTC().Truncate(time.Hour)), stamp(w.at), role, noRole, w.count, w.tree, w.previousCount, w.previousTree,
		w.elapsed, w.hourMax, w.dropped, w.root, w.name)
}

func censusAt(at time.Time, role string, count, tree int, previousCount, previousTree string, root int, name string) string {
	return censusWant{at: at, role: role, count: count, tree: tree, previousCount: previousCount, previousTree: previousTree, root: root, name: name}.line()
}

func TestCensusWritesARoleAtItsFirstCensusOfTheHourAndAtEachNewHighOfIt(t *testing.T) {
	pod := newFakePod(t)
	sleeper := fakeProcess{pid: 300, ppid: 100, args: []string{"sleep", "600"}}
	pod.add(agent(gib),
		fakeProcess{pid: 200, ppid: 100, args: []string{"bash", "-c", "make"}},
		fakeProcess{pid: 201, ppid: 200, args: []string{"make"}},
		sleeper,
	)
	clock, log := newFakeClock(), &lineLog{}
	c := newCensusOf(pod, protect("tester", 100), clock, log)
	var want []string
	census := func(what string, line ...string) {
		t.Helper()
		takeCensus(c)
		want = append(want, line...)
		if got := log.with("census "); !slices.Equal(got, want) {
			t.Fatalf("after %s the census lines are\n%q\nwant\n%q", what, got, want)
		}
		clock.advance(censusEvery)
	}

	census("the hour's first census", censusAt(clock.Now(), "tester", 4, 2, "-", "-", 200, "bash"))
	census("a census at which nothing changed")
	pod.remove(sleeper.pid)
	pod.add(fakeProcess{pid: 202, ppid: 201, args: []string{"cc", "-c", "main.c"}})
	census("the largest tree's growth past its high while the count held",
		censusAt(clock.Now(), "tester", 4, 3, "4", "2", 200, "bash"))
	pod.add(sleeper)
	census("a new process", censusAt(clock.Now(), "tester", 5, 3, "4", "3", 200, "bash"))
	pod.remove(202)
	pod.remove(sleeper.pid)
	census("the exit of two processes")
	pod.add(sleeper)
	census("a count back below the hour's high")
	pod.add(
		fakeProcess{pid: 400, ppid: 100, args: []string{"python3", "run.py"}},
		fakeProcess{pid: 401, ppid: 400, args: []string{"python3", "-c", "work()"}},
		fakeProcess{pid: 402, ppid: 400, args: []string{"python3", "-c", "work()"}},
		fakeProcess{pid: 403, ppid: 401, args: []string{"python3", "-c", "work()"}},
	)
	census("a new tree larger than the hour's largest", censusAt(clock.Now(), "tester", 8, 4, "5", "3", 400, "python3"))
	census("another census at which nothing changed")
	clock.advance(time.Hour)
	census("the next hour's first census", censusAt(clock.Now(), "tester", 8, 4, "-", "-", 400, "python3"))
	pod.remove(403)
	census("a fall in the new hour")
}

func TestCensusRootsACommandTreeAtEachProcessUnderAProtectedOneOrAnUnlistedOne(t *testing.T) {
	const omp = "/opt/omp/bin/omp"
	const (
		roleInit, shim, agentPID, broker, mux = 10, 11, 12, 13, 14
		gopls, goList, goVet                  = 15, 16, 17
		orphan, orphanChild                   = 20, 21
		command, commandChild                 = 30, 31
		unlisted                              = 40
		loopA, loopB                          = 50, 51
	)
	pod := newFakePod(t)
	pod.add(
		fakeProcess{pid: roleInit, ppid: 1, exe: "/usr/local/bin/legion", args: []string{"legion", "launcher", "role-init"}},
		fakeProcess{pid: shim, ppid: roleInit, exe: "/usr/local/bin/legion", args: []string{"legion", "worker-shim"}},
		fakeProcess{pid: agentPID, ppid: shim, exe: omp, args: []string{omp, "--mode", "rpc"}, anon: gib},
		fakeProcess{pid: broker, ppid: agentPID, exe: omp, args: []string{omp, "__omp_worker_daemon_broker"}},
		fakeProcess{pid: mux, ppid: broker, exe: omp, args: []string{omp, "__omp_worker_lsp_mux"}},
		fakeProcess{pid: gopls, ppid: mux, exe: "/usr/local/bin/gopls", args: []string{"gopls", "serve"}},
		fakeProcess{pid: goList, ppid: gopls, exe: "/usr/local/go/bin/go", args: []string{"go", "list", "./..."}},
		fakeProcess{pid: goVet, ppid: gopls, exe: "/usr/local/go/bin/go", args: []string{"go", "vet", "./..."}},
		fakeProcess{pid: orphan, ppid: roleInit, args: []string{"sleep", "600"}},
		fakeProcess{pid: orphanChild, ppid: orphan, args: []string{"sleep", "60"}},
		fakeProcess{pid: command, ppid: agentPID, args: []string{"bash", "-c", "make"}},
		fakeProcess{pid: commandChild, ppid: command, args: []string{"make"}},
		fakeProcess{pid: unlisted, ppid: 999, args: []string{"node", "server.js"}},
		fakeProcess{pid: loopA, ppid: loopB, args: []string{"python3", "a.py"}},
		fakeProcess{pid: loopB, ppid: loopA, args: []string{"python3", "b.py"}},
	)
	classify := protect("implementer", roleInit, shim, agentPID, broker, mux)
	clock, log := newFakeClock(), &lineLog{}
	c := newCensusOf(pod, classify, clock, log)
	table, err := Scan(pod.proc)
	if err != nil {
		t.Fatal(err)
	}
	var trees []string
	for _, tree := range c.commandTrees(table, classify(table)) {
		trees = append(trees, fmt.Sprintf("root=%d role=%s size=%d", tree.root.PID, tree.role, tree.size))
	}
	slices.Sort(trees)
	want := []string{
		fmt.Sprintf("root=%d role=implementer size=3", gopls),
		fmt.Sprintf("root=%d role=implementer size=2", orphan),
		fmt.Sprintf("root=%d role=implementer size=2", command),
		fmt.Sprintf("root=%d role=implementer size=1", unlisted),
	}
	if !slices.Equal(trees, want) {
		t.Fatalf("the command trees are\n%q\nwant\n%q", trees, want)
	}
	takeCensus(c)
	line := censusAt(testStart, "implementer", 15, 3, "-", "-", gopls, "gopls")
	if got := log.with("census "); !slices.Equal(got, []string{line}) {
		t.Fatalf("the census lines are %q, want %q", got, line)
	}
}

func TestCensusProtectsItsOwnProcessWhereNothingSetsItsSelf(t *testing.T) {
	self := os.Getpid()
	command, commandChild := fakeSelf+1, fakeSelf+2
	pod := newFakePod(t)
	pod.add(
		fakeProcess{pid: self, ppid: 1, exe: "/usr/local/bin/legion", args: []string{"legion", "launcher"}},
		fakeProcess{pid: command, ppid: self, args: []string{"bash", "-c", "make"}},
		fakeProcess{pid: commandChild, ppid: command, args: []string{"make"}},
	)
	classify := protect("tester")
	clock, log := newFakeClock(), &lineLog{}
	c := NewCensus(CensusConfig{Proc: pod.proc, Classify: classify, Clock: clock, Logf: log.logf})
	table, err := Scan(pod.proc)
	if err != nil {
		t.Fatal(err)
	}
	var trees []string
	for _, tree := range c.commandTrees(table, classify(table)) {
		trees = append(trees, fmt.Sprintf("root=%d role=%s size=%d", tree.root.PID, tree.role, tree.size))
	}
	want := []string{fmt.Sprintf("root=%d role=tester size=2", command)}
	if !slices.Equal(trees, want) {
		t.Fatalf("with its own process %d unprotected by the classifier and no Self set, the census's command trees are\n%q\nwant\n%q", self, trees, want)
	}
	takeCensus(c)
	line := censusAt(testStart, "tester", 3, 2, "-", "-", command, "bash")
	if got := log.with("census "); !slices.Equal(got, []string{line}) {
		t.Fatalf("the census lines are %q, want %q", got, line)
	}
}

func TestCensusFollowsTheFanOutOfINFRA8499AndEndsNothing(t *testing.T) {
	t.Parallel()
	const base = 1 << 22
	const (
		roleInit, shim, agentPID, broker, mux     = base + 1000, base + 1001, base + 1002, base + 1003, base + 1004
		reviewerInit, reviewerShim, reviewerAgent = base + 2000, base + 2001, base + 2002
		firstResting, resting                     = base + 3000, 104
		firstPrepare, prepares                    = base + 5000, 5
		firstGit                                  = base + 10000
	)
	start := time.Date(2026, 12, 19, 23, 13, 0, 0, time.UTC)
	countAt := func(s int) int {
		if s <= 184 {
			return 471 + 595*s/184
		}
		return 1066 + 620*(s-184)/171
	}
	protected := map[int]bool{
		roleInit: true, shim: true, agentPID: true, broker: true, mux: true,
		reviewerInit: true, reviewerShim: true, reviewerAgent: true,
	}
	classify := func(t *Table) map[int]Class {
		out := map[int]Class{}
		for _, p := range t.Processes() {
			role := "implementer"
			if p.PID >= reviewerInit && p.PID < firstResting {
				role = "reviewer"
			}
			out[p.PID] = Class{Role: role, Protected: protected[p.PID]}
		}
		return out
	}

	pod := newFakePod(t)
	const omp = "/opt/omp/bin/omp"
	pod.add(
		fakeProcess{pid: roleInit, ppid: 1, exe: "/usr/local/bin/legion", args: []string{"legion", "launcher", "role-init"}},
		fakeProcess{pid: shim, ppid: roleInit, exe: "/usr/local/bin/legion", args: []string{"legion", "worker-shim"}},
		fakeProcess{pid: agentPID, ppid: shim, exe: omp, args: []string{omp, "--mode", "rpc"}, anon: 2 * gib},
		fakeProcess{pid: broker, ppid: agentPID, exe: omp, args: []string{omp, "__omp_worker_daemon_broker"}},
		fakeProcess{pid: mux, ppid: broker, exe: omp, args: []string{omp, "__omp_worker_lsp_mux"}},
		fakeProcess{pid: reviewerInit, ppid: 1, exe: "/usr/local/bin/legion", args: []string{"legion", "launcher", "role-init"}},
		fakeProcess{pid: reviewerShim, ppid: reviewerInit, exe: "/usr/local/bin/legion", args: []string{"legion", "worker-shim"}},
		fakeProcess{pid: reviewerAgent, ppid: reviewerShim, exe: omp, args: []string{omp, "--mode", "rpc"}, anon: gib},
		fakeProcess{pid: reviewerInit + 10, ppid: reviewerAgent, args: []string{"bash", "-c", "make lint"}},
		fakeProcess{pid: reviewerInit + 11, ppid: reviewerInit + 10, args: []string{"make", "lint"}},
		fakeProcess{pid: reviewerInit + 12, ppid: reviewerInit + 10, args: []string{"golangci-lint", "run"}},
		fakeProcess{pid: reviewerInit + 20, ppid: reviewerAgent, args: []string{"node", "server.js"}},
		fakeProcess{pid: reviewerInit + 21, ppid: reviewerInit + 20, args: []string{"node", "worker.js"}},
	)
	count := 5
	for i := range resting {
		root := firstResting + 4*i
		pod.add(fakeProcess{pid: root, ppid: agentPID, args: []string{"bash", "-c", "tail -f build.log"}})
		for child := root + 1; child < root+4; child++ {
			pod.add(fakeProcess{pid: child, ppid: root, args: []string{"tail", "-f", "build.log"}})
		}
		count += 4
	}
	fetch := []string{"git", "-c", "fetch.negotiationAlgorithm=noop", "fetch", "origin", "--no-tags", "--no-write-fetch-head",
		"--recurse-submodules=no", "--filter=blob:none", "--stdin"}
	indexPack := []string{"git", "index-pack", "--stdin", "--fix-thin", "--promisor"}
	trees := make([][]int, prepares)
	for i := range trees {
		root := firstPrepare + i
		pod.add(fakeProcess{pid: root, ppid: agentPID, args: []string{"bash", "scripts/staged-member-run.sh", "prepare"}})
		trees[i] = []int{root}
		count++
	}
	nextGit, nextTree := firstGit, 0
	addGit := func() {
		members := trees[nextTree]
		args := fetch
		if len(members)%2 == 0 {
			args = indexPack
		}
		pod.add(fakeProcess{pid: nextGit, ppid: members[(len(members)-1)/2], args: args, anon: 6920 * kib})
		trees[nextTree] = append(members, nextGit)
		nextGit++
		nextTree = (nextTree + 1) % prepares
		count++
	}
	for range 9 * prepares {
		addGit()
	}
	if count != countAt(0) {
		t.Fatalf("the replay starts at %d of the implementer's processes, want %d", count, countAt(0))
	}

	h := newHarnessWith(t, pod, classify, Config{IssuePod: true})
	h.clock.mu.Lock()
	h.clock.now = start
	h.clock.mu.Unlock()
	h.run()
	c := NewCensus(CensusConfig{Proc: pod.proc, Classify: classify, Clock: h.clock, Logf: h.log.logf, Self: fakeSelf})
	largest := func() (int, int) {
		size, root := 0, 0
		for _, members := range trees {
			if len(members) > size {
				size, root = len(members), members[0]
			}
		}
		return size, root
	}
	size, root := largest()
	want := []string{
		censusAt(start, "implementer", count, size, "-", "-", root, "bash"),
		censusAt(start, "reviewer", 8, 3, "-", "-", reviewerInit+10, "bash"),
	}
	takeCensus(c)
	previousCount, previousTree := count, size
	for s := 1; s <= 355; s++ {
		for count < countAt(s) {
			addGit()
		}
		h.tickAfter(time.Second - h.pending.d)
		if s%2 != 0 && s != 355 {
			continue
		}
		takeCensus(c)
		size, root := largest()
		want = append(want, censusAt(h.clock.Now(), "implementer", count, size, fmt.Sprint(previousCount), fmt.Sprint(previousTree), root, "bash"))
		previousCount, previousTree = count, size
	}
	if got := h.log.with("census "); !slices.Equal(got, want) {
		t.Fatalf("the census lines are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !h.clock.Now().Equal(start.Add(355*time.Second)) || count != 1686 {
		t.Fatalf("the replay ended at %s with %d of the implementer's processes, want 23:18:55Z and 1686", h.clock.Now(), count)
	}

	var opened []int
	h.signal.mu.Lock()
	for _, handle := range h.signal.handles {
		if handle.pid != fakeSelf {
			opened = append(opened, handle.pid)
		}
	}
	h.signal.mu.Unlock()
	if tried := h.signal.attempts(); len(opened) != 0 || len(tried) != 0 {
		t.Fatalf("the fake kill opened %v and was asked to end %v, want neither; the log:\n%s", opened, tried, strings.Join(h.log.all(), "\n"))
	}
	if ended := h.log.with("ended "); len(ended) != 0 {
		t.Fatalf("the guard wrote the ended lines %q, want none", ended)
	}
	table, err := Scan(pod.proc)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(table.byPID), count+8; got != want {
		t.Fatalf("the pod holds %d processes after the replay, want every one of its %d", got, want)
	}
}

func TestMemoryGuardWritesHowLongEachScanTookRightAfterItsProcessesLine(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib),
		fakeProcess{pid: 200, ppid: 100, args: []string{"python3", "work.py"}, anon: 500 * mib},
		fakeProcess{pid: 201, ppid: 100, args: []string{"node", "server.js"}, anon: 100 * mib},
	)
	h := newIssueHarness(t, pod, protect("tester", 100))
	const perRead = 40 * time.Millisecond
	h.g.scanSmapsRead = func(int) { h.clock.advance(perRead) }
	h.run()
	h.tick()
	lines := processesLines(t, h)
	if len(lines) != 1 || lines[0].trigger != triggerHour || lines[0].at != stamp(testStart) {
		t.Fatalf("the processes lines are %+v, want one of trigger hour at %s", lines, stamp(testStart))
	}
	want := fmt.Sprintf(scanLine, triggerHour, stamp(testStart), 3*perRead)
	if want != linePrefix+"scan trigger=hour at=2026-11-14T03:00:00Z elapsed=120ms" {
		t.Fatalf("the scan line is %q, want trigger hour, at 03:00:00Z and elapsed 120ms", want)
	}
	all := h.log.all()
	at := slices.Index(all, lines[0].line)
	if at+1 >= len(all) || all[at+1] != want {
		t.Fatalf("the line after the processes line is not %q; the log:\n%s", want, strings.Join(all, "\n"))
	}
	if got := h.log.with("scan "); !slices.Equal(got, []string{want}) {
		t.Fatalf("the scan lines are %q, want %q alone", got, want)
	}
}

func TestCensusRunsOnceAndThenEveryTwoSecondsUntilItsContextEnds(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 200, ppid: 100, args: []string{"bash", "-c", "make"}})
	var censuses atomic.Int32
	tester := protect("tester", 100)
	classify := func(t *Table) map[int]Class {
		censuses.Add(1)
		return tester(t)
	}
	clock, log := newFakeClock(), &lineLog{}
	c := newCensusOf(pod, classify, clock, log)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	for want := int32(1); want <= 3; want++ {
		w := testwait.Receive[fakeWait](t, "the census's wait", clock.waits)
		if got := censuses.Load(); got != want || w.d != censusEvery {
			t.Fatalf("at wait %d the census had taken %d censuses and waits %s, want %d and %s", want, got, w.d, want, censusEvery)
		}
		w.fire <- clock.advance(w.d)
	}
	testwait.Receive[fakeWait](t, "the census's fourth wait", clock.waits)
	cancel()
	testwait.Receive[struct{}](t, "the census's return after its context ended", done)
	if got, want := log.with("census "), []string{censusAt(testStart, "tester", 2, 1, "-", "-", 200, "bash")}; !slices.Equal(got, want) {
		t.Fatalf("the census lines are %q, want %q", got, want)
	}
}

func TestCensusTurnsOffForGoodWithOneLineWhereACensusPanics(t *testing.T) {
	t.Parallel()
	pod := newFakePod(t)
	pod.add(agent(gib))
	var censuses atomic.Int32
	tester := protect("tester", 100)
	classify := func(t *Table) map[int]Class {
		if censuses.Add(1) == 2 {
			panic("a classifier that fails")
		}
		return tester(t)
	}
	clock, log := newFakeClock(), &lineLog{}
	off := make(chan struct{}, 1)
	c := NewCensus(CensusConfig{Proc: pod.proc, Classify: classify, Clock: clock, Logf: func(format string, args ...any) {
		log.logf(format, args...)
		if strings.HasPrefix(fmt.Sprintf(format, args...), linePrefix+"census off ") {
			select {
			case off <- struct{}{}:
			default:
			}
		}
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	w := testwait.Receive[fakeWait](t, "the census's first wait", clock.waits)
	w.fire <- clock.advance(w.d)
	testwait.Receive(t, "the census's off line", off)
	if off := log.with("census off "); len(off) != 1 || !strings.HasPrefix(off[0], linePrefix+"census off reason=panic: a classifier that fails at ") {
		t.Fatalf("the census's off lines are %q, want one of the panic", off)
	}
	select {
	case w := <-clock.waits:
		t.Fatalf("the census asked for a wait of %s after its panic, want none", w.d)
	default:
	}
	cancel()
	testwait.Receive[struct{}](t, "the census's return after its context ended", done)
	if got := censuses.Load(); got != 2 {
		t.Fatalf("the census took %d censuses, want 2, the second the one that panicked", got)
	}
}

func TestCensusWritesEveryRoleWhereACensusTakesLongerThanItsRest(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib),
		fakeProcess{pid: 200, ppid: 100, args: []string{"bash", "-c", "make"}},
		fakeProcess{pid: 300, ppid: 1, args: []string{"sleep", "600"}},
	)
	clock, log := newFakeClock(), &lineLog{}
	slow := false
	classify := func(t *Table) map[int]Class {
		if slow {
			clock.advance(3 * time.Second)
		}
		out := map[int]Class{}
		for _, p := range t.Processes() {
			if p.PID != 300 {
				out[p.PID] = Class{Role: "tester", Protected: p.PID == 100}
			}
		}
		return out
	}
	c := newCensusOf(pod, classify, clock, log)
	var want []string
	census := func(what string, line ...censusWant) {
		t.Helper()
		takeCensus(c)
		for _, w := range line {
			want = append(want, w.line())
		}
		if got := log.with("census "); !slices.Equal(got, want) {
			t.Fatalf("after %s the census lines are\n%q\nwant\n%q", what, got, want)
		}
	}

	census("the hour's first census",
		censusWant{at: testStart, count: 1, tree: 1, previousCount: "-", previousTree: "-", root: 300, name: "sleep"},
		censusWant{at: testStart, role: "tester", count: 2, tree: 1, previousCount: "-", previousTree: "-", root: 200, name: "bash"})
	at := clock.advance(censusEvery)
	slow = true
	census("a census of 3 seconds at which nothing rose",
		censusWant{at: at, count: 1, tree: 1, previousCount: "1", previousTree: "1", elapsed: 3 * time.Second, hourMax: 3 * time.Second, root: 300, name: "sleep"},
		censusWant{at: at, role: "tester", count: 2, tree: 1, previousCount: "2", previousTree: "1", elapsed: 3 * time.Second, hourMax: 3 * time.Second, root: 200, name: "bash"})
	slow = false
	clock.advance(censusEvery)
	census("a census that kept its time and at which nothing rose")
	at = clock.advance(censusEvery)
	pod.add(fakeProcess{pid: 201, ppid: 200, args: []string{"make"}})
	census("a new process",
		censusWant{at: at, role: "tester", count: 3, tree: 2, previousCount: "2", previousTree: "1", hourMax: 3 * time.Second, root: 200, name: "bash"})
	at = clock.advance(time.Hour)
	census("the next hour's first census",
		censusWant{at: at, count: 1, tree: 1, previousCount: "-", previousTree: "-", root: 300, name: "sleep"},
		censusWant{at: at, role: "tester", count: 3, tree: 2, previousCount: "-", previousTree: "-", root: 200, name: "bash"})
}

func TestCensusTellsARoleNamedNoneFromTheProcessesOfNoRole(t *testing.T) {
	pod := newFakePod(t)
	pod.add(
		fakeProcess{pid: 100, ppid: 1, args: []string{"omp", "--mode", "rpc"}},
		fakeProcess{pid: 200, ppid: 100, args: []string{"bash", "-c", "make"}},
		fakeProcess{pid: 201, ppid: 200, args: []string{"make"}},
		fakeProcess{pid: 300, ppid: 1, args: []string{"node", "server.js"}},
		fakeProcess{pid: 400, ppid: 1, args: []string{"sleep", "600"}},
	)
	classify := func(t *Table) map[int]Class {
		out := map[int]Class{}
		for _, p := range t.Processes() {
			switch {
			case p.PID == 400:
				out[p.PID] = Class{Role: "-"}
			case p.PID != 300:
				out[p.PID] = Class{Role: "none", Protected: p.PID == 100}
			}
		}
		return out
	}
	clock, log := newFakeClock(), &lineLog{}
	c := newCensusOf(pod, classify, clock, log)
	takeCensus(c)
	want := []string{
		censusAt(testStart, "", 1, 1, "-", "-", 300, "node"),
		censusAt(testStart, "-", 1, 1, "-", "-", 400, "sleep"),
		censusAt(testStart, "none", 3, 2, "-", "-", 200, "bash"),
	}
	if got := log.with("census "); !slices.Equal(got, want) {
		t.Fatalf("the census lines are\n%q\nwant\n%q", got, want)
	}
	if !strings.Contains(want[0], " role=- no_role=yes count=1 ") || !strings.Contains(want[1], " role=- no_role=no count=1 ") ||
		!strings.Contains(want[2], " role=none no_role=no count=3 ") {
		t.Fatalf("the census lines %q do not tell the roles named none and - from no role", want)
	}
}

func TestCensusDropsALineWhereItsQueueIsFullAndCountsIt(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 200, ppid: 100, args: []string{"bash", "-c", "make"}})
	clock, log := newFakeClock(), &lineLog{}
	c := newCensusOf(pod, protect("tester", 100), clock, log)
	c.lines = make(chan string, 1)
	c.take()
	for pid := 201; pid <= 202; pid++ {
		clock.advance(censusEvery)
		pod.add(fakeProcess{pid: pid, ppid: 200, args: []string{"make"}})
		c.take()
	}
	writeQueued(c)
	at := clock.advance(censusEvery)
	pod.add(fakeProcess{pid: 203, ppid: 200, args: []string{"make"}})
	takeCensus(c)
	want := []string{
		censusAt(testStart, "tester", 2, 1, "-", "-", 200, "bash"),
		censusWant{at: at, role: "tester", count: 5, tree: 4, previousCount: "4", previousTree: "3", dropped: 2, root: 200, name: "bash"}.line(),
	}
	if got := log.with("census "); !slices.Equal(got, want) {
		t.Fatalf("the census lines are\n%q\nwant\n%q", got, want)
	}
}

func TestCensusGoesOnWhileItsWriterIsHeldInAWrite(t *testing.T) {
	t.Parallel()
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 200, ppid: 100, args: []string{"bash", "-c", "make"}})
	clock, log := newFakeClock(), &lineLog{}
	held, release := make(chan struct{}), make(chan struct{})
	written := make(chan struct{}, 3)
	var writes atomic.Int32
	logf := func(format string, args ...any) {
		if writes.Add(1) == 1 {
			close(held)
			<-release
		}
		log.logf(format, args...)
		select {
		case written <- struct{}{}:
		default:
		}
	}
	c := NewCensus(CensusConfig{Proc: pod.proc, Classify: protect("tester", 100), Clock: clock, Logf: logf, Self: fakeSelf})
	c.lines = make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	testwait.Receive[struct{}](t, "the writer's first write, of the first census's line", held)
	for pid := 201; pid <= 203; pid++ {
		w := testwait.Receive[fakeWait](t, "the census's rest while its writer is held", clock.waits)
		pod.add(fakeProcess{pid: pid, ppid: 200, args: []string{"make"}})
		w.fire <- clock.advance(w.d)
	}
	w := testwait.Receive[fakeWait](t, "the census's rest after three censuses taken while its writer was held", clock.waits)
	close(release)
	testwait.Receive(t, "the held line", written)
	testwait.Receive(t, "the queued line", written)
	pod.add(fakeProcess{pid: 204, ppid: 200, args: []string{"make"}})
	at := clock.advance(w.d)
	w.fire <- at
	testwait.Receive(t, "the line after the two dropped", written)
	cancel()
	testwait.Receive[struct{}](t, "the census's return after its context ended", done)
	want := []string{
		censusAt(testStart, "tester", 2, 1, "-", "-", 200, "bash"),
		censusAt(testStart.Add(censusEvery), "tester", 3, 2, "2", "1", 200, "bash"),
		censusWant{at: at, role: "tester", count: 6, tree: 5, previousCount: "5", previousTree: "4", dropped: 2, root: 200, name: "bash"}.line(),
	}
	if got := log.with("census "); !slices.Equal(got, want) {
		t.Fatalf("the census lines are\n%q\nwant\n%q", got, want)
	}
}

func TestCensusReturnsWithinItsWaitWhileItsWriterIsHeldInAWrite(t *testing.T) {
	pod := newFakePod(t)
	pod.add(agent(gib), fakeProcess{pid: 200, ppid: 100, args: []string{"bash", "-c", "make"}})
	clock := newFakeClock()
	held, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var writes atomic.Int32
	logf := func(string, ...any) {
		if writes.Add(1) == 1 {
			close(held)
		}
		<-release
	}
	c := NewCensus(CensusConfig{Proc: pod.proc, Classify: protect("tester", 100), Clock: clock, Logf: logf, Self: fakeSelf})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	testwait.Receive[struct{}](t, "the writer's first write, of the first census's line", held)
	testwait.Receive[fakeWait](t, "the census's first rest", clock.waits)
	cancelled := time.Now()
	cancel()
	testwait.ReceiveWithin[struct{}](t, censusWriterWait+5*time.Second, "the census's return while its writer was held in a write",
		"Run waits for a held writer at most censusWriterWait", done)
	if took := time.Since(cancelled); took < censusWriterWait {
		t.Fatalf("Run returned %s after its context ended, while its writer was held, want after its wait of %s", took, censusWriterWait)
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("the writer began %d writes, want the one it is held in", got)
	}
}

func TestCensusTriesItsUnreadLineAgainWhereItsQueueWasFull(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "proc")
	clock, log := newFakeClock(), &lineLog{}
	c := NewCensus(CensusConfig{Proc: missing, Clock: clock, Logf: log.logf})
	c.lines = make(chan string, 1)
	c.lines <- "a line queued before"
	c.take()
	writeQueued(c)
	if got := log.all(); !slices.Equal(got, []string{"a line queued before"}) {
		t.Fatalf("after a failed listing with the queue full the lines are %q, want the one queued before alone", got)
	}
	for range 2 {
		clock.advance(censusEvery)
		takeCensus(c)
	}
	unread := log.with("census unread ")
	if len(unread) != 1 || !strings.HasPrefix(unread[0], linePrefix+"census unread reason=open "+missing+": ") {
		t.Fatalf("the census's unread lines are %q, want one, of the listing of %s", unread, missing)
	}
}
