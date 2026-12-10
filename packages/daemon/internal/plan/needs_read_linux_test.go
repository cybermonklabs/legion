//go:build linux

package plan

import (
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// readBound is the most CPU time of its own thread that FromBlocks may spend reading each plan of
// TestEachNeedOfAPlanIsReadInLinearTime. The read takes about 10 ms and 60 ms of it on those
// plans, and the read that scanned the needs a task had kept took 10.6 s and 5.58 s.
const readBound = time.Second

// threadCPU is the CPU time the calling thread has spent, its user and its system time. The caller
// locks its goroutine to that thread, so the reading counts its own work and no other test's, and
// a busy machine, which makes the thread wait, adds nothing to it.
func threadCPU(t *testing.T) time.Duration {
	t.Helper()
	var usage unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_THREAD, &usage); err != nil {
		t.Fatalf("read the thread's CPU time: %v", err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

// FromBlocks reads each `needs` word of a task once and looks it up in a set of the ids and of the
// words the task has kept already (resolved), so the read takes time linear in the words. Each
// plan below is read within readBound of the thread's own CPU time, and its task a needs each task
// its words name, once, and keeps each word that names no task, once: 50,000 words that name no
// task, each written twice, and a task that needs each of 50,000 others. The fault is a read that
// scans what the task has kept for each word, quadratic in the words of one block; the control is
// resolved with slices.Contains over the needs and the words kept in place of its two sets.
//
// A count of steps cannot hold this read, as one holds the check of cycles. resolved makes one
// lookup for each word, by a set or by a scan, and the scan's loop runs inside slices.Contains, in
// the standard library, where no count of this package runs: a count the read kept would read the
// same with the scan as without it. So the read is held to 1 s of the thread's CPU time: in this
// pull request's runs the right read took 10 to 80 ms of it on these plans, and the control 3.9 to
// 15.8 s. It catches that scan at these sizes; it proves no bound of time in general.
func TestEachNeedOfAPlanIsReadInLinearTime(t *testing.T) {
	// needing is a plan of a task a whose `needs` writes words, then a task of each id of ids.
	needing := func(words []string, ids []string) []Block {
		blocks := []Block{{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"needs": strings.Join(words, " ")}}}
		for _, id := range ids {
			blocks = append(blocks, Block{ID: id, Type: TaskBlockType})
		}
		return blocks
	}
	for _, tc := range []struct {
		name              string
		blocks            []Block
		needs, unresolved []string
	}{
		{name: "50,000 words that name no task, each twice", blocks: needing(append(numbered("x", 50_000), numbered("x", 50_000)...), nil), unresolved: numbered("x", 50_000)},
		{name: "one task needing each of 50,000 others", blocks: needing(numbered("t", 50_000), numbered("t", 50_000)), needs: numbered("t", 50_000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			before := threadCPU(t)
			p, err := FromBlocks("plan-md", planDocument, 1, tc.blocks)
			spent := threadCPU(t) - before
			if err != nil {
				t.Fatalf("FromBlocks(%s): %v", tc.name, err)
			}
			if got := p.Tasks[0]; !reflect.DeepEqual(got.Needs, tc.needs) || !reflect.DeepEqual(got.Unresolved, tc.unresolved) {
				t.Fatalf("FromBlocks(%s): a needs %d tasks and keeps %d words, want %d and %d", tc.name, len(got.Needs), len(got.Unresolved), len(tc.needs), len(tc.unresolved))
			}
			if spent > readBound {
				t.Fatalf("FromBlocks(%s) spent %v of its thread's CPU, want at most %v", tc.name, spent, readBound)
			}
			t.Logf("FromBlocks(%s) spent %v of its thread's CPU", tc.name, spent)
		})
	}
}

// parentsBound is the most CPU time of its own thread that FromBlocks may spend reading each plan
// of TestEachParentOfAPlanIsReadInLinearTime.
const parentsBound = time.Second

// A task block names the block it stands under (`parent`), and Places reads each block's place
// from its chain of parents. A plan document of 1 MiB holds a chain of about 14,000 task blocks,
// each under the one before, once Dispatch creates `parent`. Places takes time linear in the
// blocks: one walk settles each block (cycleOf), and each place is read once. Each plan below is
// read within parentsBound of the thread's own CPU time: a chain of 4,000 blocks under a task with
// no sub-owner, each an element of it; a ring of 4,000, which FromBlocks refuses naming its first
// 20 blocks and counting the rest; and a chain of 14,000. The fault is a walk from every block to
// the top that scans the chain it has walked at each step, cubic in the chain: about 1.1×10¹⁰
// comparisons at 4,000 and 4.6×10¹¹ at 14,000. The control is Places with that walk planted,
// which spends far more than parentsBound on the first plan and stops there, so the test never
// starts the chain of 14,000 under it. The bound catches that walk at these sizes; it proves no
// bound of time in general.
func TestEachParentOfAPlanIsReadInLinearTime(t *testing.T) {
	// chain is the task a, then n task blocks t0 … t<n-1>, t0 under a and each other under the one
	// before; in a ring, t0 stands under the last instead.
	chain := func(n int, ring bool) []Block {
		blocks := []Block{{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer"}}}
		for i := range n {
			above := "a"
			switch {
			case ring && i == 0:
				above = fmt.Sprintf("t%d", n-1)
			case i > 0:
				above = fmt.Sprintf("t%d", i-1)
			}
			blocks = append(blocks, withParent(Block{ID: fmt.Sprintf("t%d", i), Type: TaskBlockType}, above))
		}
		return blocks
	}
	// The ring's walk from t0, its first block in the document, goes up through t3999, t3998 and so
	// on, so the reason names t0 and the 19 blocks above it, and counts the other 3,980.
	named := []string{"t0"}
	for i := 3_999; len(named) < MostReasons; i-- {
		named = append(named, fmt.Sprintf("t%d", i))
	}
	ringReason := "task blocks " + strings.Join(named, ", ") + " and 3980 more stand under each other, so none of them has a place in the plan"
	for _, tc := range []struct {
		name     string
		blocks   []Block
		elements int
		err      string
	}{
		{name: "a chain of 4,000", blocks: chain(4_000, false), elements: 4_000},
		{name: "a ring of 4,000", blocks: chain(4_000, true), err: ringReason},
		{name: "a chain of 14,000", blocks: chain(14_000, false), elements: 14_000},
	} {
		// One plan after another, not as subtests: under the control the first plan fails the test
		// and no later one runs.
		runtime.LockOSThread()
		before := threadCPU(t)
		p, err := FromBlocks("plan-md", planDocument, 1, tc.blocks)
		spent := threadCPU(t) - before
		runtime.UnlockOSThread()
		switch {
		case tc.err != "" && (err == nil || err.Error() != tc.err):
			t.Fatalf("FromBlocks(%s) = %v, want the error %q", tc.name, err, tc.err)
		case tc.err == "" && err != nil:
			t.Fatalf("FromBlocks(%s): %v", tc.name, err)
		case tc.err == "" && (len(p.Tasks) != 1 || p.Tasks[0].ID != "a" || len(p.Elements) != tc.elements):
			t.Fatalf("FromBlocks(%s) holds %d tasks and %d elements, want task a alone and %d elements", tc.name, len(p.Tasks), len(p.Elements), tc.elements)
		case spent > parentsBound:
			t.Fatalf("FromBlocks(%s) spent %v of its thread's CPU, want at most %v", tc.name, spent, parentsBound)
		}
		t.Logf("FromBlocks(%s) spent %v of its thread's CPU", tc.name, spent)
	}
}

// cyclesBound is the most CPU time of its own thread that cycles may spend on each plan of
// TestTheCheckOfCyclesTakesTimeLinearInThePlan.
const cyclesBound = time.Second

// Dispatch takes an owner's plan of 10,000 tasks in a ring, and register_plan reads one of 40,000
// (api's TestRegisterPlanAnswersAPlanOfManyCausesWithinABound). A search from each task of a set
// of tasks that need each other, which named the shortest cycle through each one, follows each
// need of the set once for each of its tasks, quadratic on a ring. So the check of cycles takes
// time linear in the plan: one pass finds the sets (components), and one breadth-first search
// from the first task of each set that holds a cycle names it (cycleFrom), so a task joins at most
// one search. Each plan below gives its cycles, the ring's one cycle through every task, the
// complete graph's shortest cycle from its first task, and one cycle for each task that needs
// itself, within cyclesBound of the thread's own CPU time. The fault is a search from every task
// of a set; the control is cycles with that search planted, under which the ring of 40,000 tasks
// follows each of its needs 40,000 times. Only the ring holds the fault: on the complete graph
// and on the tasks that need themselves each search ends in its first round, so the planted search
// costs little there. The bound catches that search at this size; it proves no bound of time in
// general.
func TestTheCheckOfCyclesTakesTimeLinearInThePlan(t *testing.T) {
	ring := make([]Task, 40_000)
	ringCycle := make([]string, len(ring))
	for i := range ring {
		ring[i] = Task{ID: fmt.Sprintf("t%05d", i), Needs: []string{fmt.Sprintf("t%05d", (i+1)%len(ring))}}
		ringCycle[i] = ring[i].ID
	}
	complete := make([]Task, 300)
	for i := range complete {
		complete[i].ID = fmt.Sprintf("t%03d", i)
		for j := range complete {
			if j != i {
				complete[i].Needs = append(complete[i].Needs, fmt.Sprintf("t%03d", j))
			}
		}
	}
	itself := make([]Task, 10_000)
	itselfCycles := make([][]string, len(itself))
	for i := range itself {
		itself[i] = Task{ID: fmt.Sprintf("t%05d", i), Needs: []string{fmt.Sprintf("t%05d", i)}}
		itselfCycles[i] = []string{itself[i].ID}
	}
	for _, tc := range []struct {
		name  string
		tasks []Task
		want  [][]string
	}{
		{"a ring of 40,000 tasks", ring, [][]string{ringCycle}},
		{"300 tasks each needing all the others", complete, [][]string{{"t000", "t001"}}},
		{"10,000 tasks each needing itself", itself, itselfCycles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			before := threadCPU(t)
			found := cycles(tc.tasks)
			spent := threadCPU(t) - before
			if !reflect.DeepEqual(found, tc.want) {
				t.Fatalf("cycles(%s) found %d cycles, want %d: %s", tc.name, len(found), len(tc.want), firstOther(found, tc.want))
			}
			if spent > cyclesBound {
				t.Fatalf("cycles(%s) spent %v of its thread's CPU, want at most %v", tc.name, spent, cyclesBound)
			}
			t.Logf("cycles(%s) spent %v of its thread's CPU", tc.name, spent)
		})
	}
}

// firstOther names the first cycle found that differs from the one wanted at its place, each by
// its first five tasks and its length, so a failure of a 40,000-task ring stays readable.
func firstOther(found, want [][]string) string {
	short := func(cycle []string) string {
		return fmt.Sprintf("%v (%d tasks)", cycle[:min(len(cycle), 5)], len(cycle))
	}
	for i := range max(len(found), len(want)) {
		switch {
		case i >= len(found):
			return fmt.Sprintf("cycle %d is missing, want %s", i, short(want[i]))
		case i >= len(want):
			return fmt.Sprintf("cycle %d is %s, want none", i, short(found[i]))
		case !reflect.DeepEqual(found[i], want[i]):
			return fmt.Sprintf("cycle %d is %s, want %s", i, short(found[i]), short(want[i]))
		}
	}
	return "every cycle as wanted"
}

// waitsBound is the most CPU time of its own thread that the check of waits that form a cycle
// (attestationsOf, then waitCycles), or every check of a plan (Refusals), may spend on each plan of
// TestTheCheckOfWaitsInACycleTakesTimeLinearInThePlan.
const waitsBound = 2 * time.Second

// The finish of a task waits for the report of each step that attests a task it builds on (R24 of
// the root), and in a chain of implementation tasks, each needing the one before, a task builds on
// every task before it: a wait of each finish for each such report is quadratic in the chain, some
// 5×10⁷ waits at 10,000 tasks. So those waits go through one node of each set of reports (waitsOf):
// the finish of a task waits for its node buildsOn, which waits for the node of each task it needs,
// each of which waits for its own, and the graph is linear in the tasks, their needs, their steps
// and the tasks each attests. Its cycles are found as the cycles of needs are: one pass finds the
// sets (components), and one search of each set names its cycle (cycleFrom). Each plan below
// gives its cycles within waitsBound of the thread's own CPU time: a chain of 10,000 implementation
// tasks, which waits in no cycle; a ring of 5,000 tasks that merge by themselves and 5,000 testers,
// each attesting one of them and needing it and the next, so that each waits for the merge of the
// next, one cycle of 20,000 events; and 2,500 copies of four tasks whose two testers each wait for
// the merge of the task the other attests, 2,500 cycles of eight events. The fault is a wait of
// each finish for each report of the tasks it builds on; the control is waitsOf with those waits
// added, each finish's by a walk of its task's needs, under which the chain's graph holds 5×10⁷
// waits. The bound catches it at this size; it proves no bound of time in general.
func TestTheCheckOfWaitsInACycleTakesTimeLinearInThePlan(t *testing.T) {
	t.Parallel()
	steps := func(words string) []Step {
		parsed, err := ParseSteps(words)
		if err != nil {
			t.Fatalf("ParseSteps(%s): %v", words, err)
		}
		return parsed
	}
	implementer, reviewed, tester := steps("implementer"), steps("implementer reviewer"), steps("tester")
	chain := make([]Task, 10_000)
	for i := range chain {
		chain[i] = Task{ID: fmt.Sprintf("t%05d", i), Steps: reviewed}
		if i > 0 {
			chain[i].Needs = []string{chain[i-1].ID}
		}
	}
	const pairs = 5_000
	ring := make([]Task, 0, 2*pairs)
	for i := range pairs {
		ring = append(ring, Task{ID: fmt.Sprintf("a%05d", i), Steps: implementer, Merges: true})
	}
	ringCycle := make([]event, 0, 4*pairs)
	for i := range pairs {
		attested, next := fmt.Sprintf("a%05d", i), fmt.Sprintf("a%05d", (i+1)%pairs)
		ring = append(ring, Task{ID: fmt.Sprintf("t%05d", i), Steps: tester, Needs: []string{attested, next}, Attests: []string{attested}})
		ringCycle = append(ringCycle, event{kind: finishEvent, task: i}, event{kind: reportEvent, task: pairs + i, step: 1},
			event{kind: startEvent, task: pairs + i}, event{kind: mergeEvent, task: (i + 1) % pairs})
	}
	const copies = 2_500
	fours := make([]Task, 0, 4*copies)
	fourCycles := make([][]event, 0, copies)
	for k := range copies {
		a, b := fmt.Sprintf("a%04d", k), fmt.Sprintf("b%04d", k)
		fours = append(fours, Task{ID: a, Steps: implementer, Merges: true}, Task{ID: b, Steps: implementer, Merges: true},
			Task{ID: fmt.Sprintf("ta%04d", k), Steps: tester, Needs: []string{a, b}, Attests: []string{a}},
			Task{ID: fmt.Sprintf("tb%04d", k), Steps: tester, Needs: []string{a, b}, Attests: []string{b}})
		at := 4 * k
		fourCycles = append(fourCycles, []event{{kind: finishEvent, task: at}, {kind: reportEvent, task: at + 2, step: 1}, {kind: startEvent, task: at + 2},
			{kind: mergeEvent, task: at + 1}, {kind: finishEvent, task: at + 1}, {kind: reportEvent, task: at + 3, step: 1}, {kind: startEvent, task: at + 3},
			{kind: mergeEvent, task: at}})
	}
	for _, tc := range []struct {
		name  string
		tasks []Task
		want  [][]event
	}{
		{"a chain of 10,000 implementation tasks", chain, nil},
		{"a ring of 5,000 tasks that merge and 5,000 testers", ring, [][]event{ringCycle}},
		{"2,500 sets of two tasks that merge and their two testers", fours, fourCycles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			before := threadCPU(t)
			found := waitCycles(attestationsOf(Plan{Tasks: tc.tasks}, builtin, nil), false)
			spent := threadCPU(t) - before
			if len(found) != len(tc.want) {
				t.Fatalf("waitCycles(%s) found %d cycles, want %d", tc.name, len(found), len(tc.want))
			}
			for i := range found {
				if !reflect.DeepEqual(found[i], tc.want[i]) {
					t.Fatalf("cycle %d of %s holds %d events from %+v, want %d from %+v", i, tc.name, len(found[i]), found[i][:min(len(found[i]), 4)],
						len(tc.want[i]), tc.want[i][:min(len(tc.want[i]), 4)])
				}
			}
			if spent > waitsBound {
				t.Fatalf("the check of waits of %s spent %v of its thread's CPU, want at most %v", tc.name, spent, waitsBound)
			}
			t.Logf("the check of waits of %s spent %v of its thread's CPU", tc.name, spent)
		})
	}

	// The refusals that R24 of the root brings read every task's targets, and every cause of a
	// plan is collected whatever else refuses it, so these plans are judged whole (Refusals), each
	// within waitsBound, each plan's causes counted in full past the MostReasons it names:
	//   - a chain of 20,000 testers, the first needing a, `implementer reviewer`, and each the one
	//     before, each of which attests a alone, none refused;
	//   - a tester that needs and names in attests each of 20,000 tasks a, none refused;
	//   - a chain of 20,000 testers, each needing the one before and naming in attests the one
	//     before that, none refused;
	//   - 20,000 testers, the first needing each of 20,000 tasks a and the others the one or two
	//     before, each naming the first a in attests, none refused;
	//   - 20,000 tasks m that merge by themselves, each needed by w, which h needs, while t needs m
	//     and h and attests m, so each t needs, through h, a task that waits for the merge of m,
	//     20,000 causes, and one cycle of their waits;
	//   - a later version of a plan whose 20,000 tasks a are done, which adds a tester for each that
	//     needs it, 20,000 causes;
	//   - a task of 20,000 implementer steps, each of its own key, and 20,000 testers, each of one
	//     of those keys, that need it, 20,000 causes, beside the role it names twice;
	//   - 20,000 testers, each needing l and r, which need the two halves of 20,000 tasks a, and
	//     each naming the first a in attests, and z, which needs each of them, none refused.
	// The faults are a walk of each tester's needs from its own (Attested for each task in
	// attestationsOf), a search of a task's needs for each word of its attests, a search back from
	// each task an attests word names, a copy of each list a union reads, a merge of each union of
	// the same lists anew (targetsOf), a search back from the tasks that wait for each m
	// (mergeWaitReasons), a read of the done tasks for each task a step attests
	// (doneAttestedReasons), and a copy of every key of a task for each tester that attests it
	// (attesterKeyReasons), each quadratic in its plan; the merges' passes, one for each 64 m, are
	// held to the bound at this size.
	const many = 20_000
	attesters := []Task{{ID: "a", Steps: reviewed}}
	for i := range many {
		attesters = append(attesters, Task{ID: fmt.Sprintf("t%05d", i), Steps: tester, Needs: []string{attesters[i].ID}})
	}
	waiting := []Task{{ID: "h", Steps: reviewed}}
	for i := range many {
		m, w := fmt.Sprintf("m%05d", i), fmt.Sprintf("w%05d", i)
		waiting[0].Needs = append(waiting[0].Needs, w)
		waiting = append(waiting, Task{ID: m, Steps: reviewed, Merges: true}, Task{ID: w, Steps: reviewed, Needs: []string{m}},
			Task{ID: fmt.Sprintf("t%05d", i), Steps: tester, Needs: []string{m, "h"}, Attests: []string{m}})
	}
	held := Plan{ArtifactID: "plan-md", Version: 1, Tasks: []Task{{ID: "z", Steps: tester}}}
	later := Plan{ArtifactID: "plan-md", Version: 2, Tasks: []Task{{ID: "z", Steps: tester}}}
	var done []string
	for i := range many {
		a := fmt.Sprintf("a%05d", i)
		done = append(done, a)
		held.Tasks = append(held.Tasks, Task{ID: a, Steps: reviewed})
		held.Tasks[0].Needs = append(held.Tasks[0].Needs, a)
		later.Tasks = append(later.Tasks, Task{ID: a, Steps: reviewed}, Task{ID: fmt.Sprintf("t%05d", i), Steps: tester, Needs: []string{a}})
		later.Tasks[0].Needs = append(later.Tasks[0].Needs, fmt.Sprintf("t%05d", i))
	}
	everyA := Task{ID: "t", Steps: tester}
	attestsEvery := []Task{}
	for i := range many {
		a := fmt.Sprintf("a%05d", i)
		attestsEvery = append(attestsEvery, Task{ID: a, Steps: reviewed})
		everyA.Needs, everyA.Attests = append(everyA.Needs, a), append(everyA.Attests, a)
	}
	attestsEvery = append(attestsEvery, everyA)
	skipping := []Task{{ID: "a", Steps: reviewed}}
	for i := range many {
		task := Task{ID: fmt.Sprintf("t%05d", i), Steps: tester, Needs: []string{skipping[i].ID}}
		if i >= 2 {
			task.Attests = []string{skipping[i-1].ID}
		}
		skipping = append(skipping, task)
	}
	unions := []Task{}
	first := Task{ID: "t00000", Steps: tester, Attests: []string{"a00000"}}
	for i := range many {
		a := fmt.Sprintf("a%05d", i)
		unions = append(unions, Task{ID: a, Steps: reviewed})
		first.Needs = append(first.Needs, a)
	}
	unions = append(unions, first)
	for i := 1; i < many; i++ {
		task := Task{ID: fmt.Sprintf("t%05d", i), Steps: tester, Needs: []string{fmt.Sprintf("t%05d", i-1)}, Attests: []string{"a00000"}}
		if i >= 2 {
			task.Needs = append(task.Needs, fmt.Sprintf("t%05d", i-2))
		}
		unions = append(unions, task)
	}
	keyedSteps := make([]Step, 0, many+1)
	keyedTasks := []Task{{ID: "a"}, {ID: "z", Steps: tester}}
	for i := range many {
		key := fmt.Sprintf("k%05d", i)
		keyedSteps = append(keyedSteps, Step{Role: "implementer", Key: key})
		id := fmt.Sprintf("t%05d", i)
		keyedTasks = append(keyedTasks, Task{ID: id, Steps: []Step{{Role: "tester", Key: key}}, Needs: []string{"a"}})
		keyedTasks[1].Needs = append(keyedTasks[1].Needs, id)
	}
	keyedTasks[0].Steps = append(keyedSteps, Step{Role: "reviewer"})
	left := Task{ID: "l", Steps: tester, Attests: []string{"a00000"}}
	right := Task{ID: "r", Steps: tester, Attests: []string{fmt.Sprintf("a%05d", many/2)}}
	whole := Task{ID: "z", Steps: tester, Attests: []string{"a00000"}}
	var halves []Task
	for i := range many {
		a, id := fmt.Sprintf("a%05d", i), fmt.Sprintf("t%05d", i)
		if i < many/2 {
			left.Needs = append(left.Needs, a)
		} else {
			right.Needs = append(right.Needs, a)
		}
		halves = append(halves, Task{ID: a, Steps: reviewed}, Task{ID: id, Steps: tester, Needs: []string{"l", "r"}, Attests: []string{"a00000"}})
		whole.Needs = append(whole.Needs, id)
	}
	halves = append(halves, left, right, whole)
	// counted is the reason that counts the causes of kind, of which the plan has found, past the
	// MostReasons named.
	counted := func(kind cause, found int) Refusal {
		return Refusal{Reason: fmt.Sprintf("Legion leaves out %d more of the %s: this answer names the first %d.", found-MostReasons, causeWords[kind], MostReasons)}
	}
	for _, tc := range []struct {
		name     string
		plan     Plan
		standing Standing
		// named is the count of reasons of each kind of cause, and want the other reasons.
		named map[cause]int
		want  []Refusal
	}{
		{name: "a chain of 20,000 testers that attest one task", plan: Plan{Tasks: attesters}},
		{name: "a tester that needs and attests 20,000 tasks", plan: Plan{Tasks: attestsEvery}},
		{name: "a chain of 20,000 testers, each attesting the one before the one it needs", plan: Plan{Tasks: skipping}},
		{name: "a chain of 20,000 testers, each needing the two before and attesting one task", plan: Plan{Tasks: unions}},
		{name: "20,000 testers that wait for the merge of the tasks they attest", plan: Plan{Tasks: waiting},
			named: map[cause]int{mergeWait: MostReasons, waitCycle: 1}, want: []Refusal{counted(mergeWait, many)}},
		{name: "20,000 testers a later version adds of done tasks", plan: later, standing: Standing{Later: true, Held: &held, Done: done},
			named: map[cause]int{attestsDone: MostReasons}, want: []Refusal{counted(attestsDone, many)}},
		{name: "20,000 testers of the keys of a task's 20,000 implementer steps", plan: Plan{Tasks: keyedTasks},
			named: map[cause]int{roleTwice: 1, attesterKey: MostReasons}, want: []Refusal{counted(attesterKey, many)}},
		{name: "20,000 testers that each need the same two halves of 20,000 tasks", plan: Plan{Tasks: halves}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			before := threadCPU(t)
			got := Refusals(tc.plan, builtin, tc.standing)
			spent := threadCPU(t) - before
			named := map[cause]int{}
			for _, r := range got {
				if slices.Contains(tc.want, r) || besideTheMerges(r) {
					continue
				}
				kind, ok := kindOf(r)
				if !ok {
					t.Errorf("Refusals of %s holds the reason %+v, of no cause the case names", tc.name, r)
					continue
				}
				named[kind]++
			}
			if !maps.Equal(named, tc.named) {
				t.Errorf("Refusals of %s names %v reasons of each kind of cause, want %v", tc.name, named, tc.named)
			}
			for _, want := range tc.want {
				if !slices.Contains(got, want) {
					t.Errorf("Refusals of %s holds no reason %q", tc.name, want.Reason)
				}
			}
			if spent > waitsBound {
				t.Fatalf("the checks of %s spent %v of its thread's CPU, want at most %v", tc.name, spent, waitsBound)
			}
			t.Logf("the checks of %s spent %v of its thread's CPU", tc.name, spent)
		})
	}
}
