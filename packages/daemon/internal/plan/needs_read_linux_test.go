//go:build linux

package plan

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const readBound = time.Second

func threadCPU(t *testing.T) time.Duration {
	t.Helper()
	var usage unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_THREAD, &usage); err != nil {
		t.Fatalf("read the thread's CPU time: %v", err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func TestEachNeedOfAPlanIsReadInLinearTime(t *testing.T) {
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

const unreadBound = time.Second

func TestAPlanOfManyUnreadRolesIsJudgedInLinearTime(t *testing.T) {
	const half = 50_000
	secondAgents := numbered("r", half)
	for i := range half {
		secondAgents = append(secondAgents, secondAgents[i]+"-2")
	}
	padded := make([]string, 31_000)
	for i := range padded {
		padded[i] = fmt.Sprintf("r-%030d", i+2)
	}
	for _, tc := range []struct {
		name     string
		names    []string
		numbered int
	}{
		{name: "100,000 roles, half of them second agents' names", names: secondAgents, numbered: half},
		{name: "31,000 zero-padded names of 32 bytes", names: padded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := make([]Step, 0, 1+len(tc.names))
			steps = append(steps, Step{Role: "implementer"})
			for _, name := range tc.names {
				steps = append(steps, Step{Role: name})
			}
			p := Plan{Tasks: []Task{{ID: "a", Steps: steps}}}
			d := Deployment{Roles: BuiltinRoles(), Unread: tc.names}
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			before := threadCPU(t)
			refusals := Validate(p, d)
			spent := threadCPU(t) - before
			want := 0
			if tc.numbered > 0 {
				want = MostReasons + 1
			}
			count := fmt.Sprintf("Legion leaves out %d more of", tc.numbered-MostReasons)
			if len(refusals) != want || (want > 0 && !strings.HasPrefix(refusals[len(refusals)-1].Reason, count)) {
				t.Fatalf("Validate of %s = %d refusals, last %+v; want %d, the last counting %d more", tc.name, len(refusals), refusals[max(len(refusals)-1, 0):], want, tc.numbered-MostReasons)
			}
			if spent > unreadBound {
				t.Fatalf("Validate of %s spent %v of its thread's CPU, want at most %v", tc.name, spent, unreadBound)
			}
			t.Logf("Validate of %s spent %v of its thread's CPU", tc.name, spent)
		})
	}
}

const parentsBound = time.Second

func TestEachParentOfAPlanIsReadInLinearTime(t *testing.T) {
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

const cyclesBound = time.Second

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

const attestationBound = time.Second

func TestTheCheckOfAttestationTakesTimeLinearInThePlan(t *testing.T) {
	const size = 40_000
	reviewer := []Step{{Role: "reviewer"}}
	chain := make([]Task, size+1)
	ring := make([]Task, size)
	for i := range size {
		chain[i] = Task{ID: fmt.Sprintf("t%05d", i), Steps: reviewer, Needs: []string{fmt.Sprintf("t%05d", i+1)}}
		ring[i] = Task{ID: fmt.Sprintf("t%05d", i), Steps: reviewer, Needs: []string{fmt.Sprintf("t%05d", (i+1)%size)}}
	}
	chain[size] = Task{ID: fmt.Sprintf("t%05d", size), Steps: []Step{{Role: "implementer"}}}
	d := Deployment{Roles: BuiltinRoles()}
	for _, tc := range []struct {
		name  string
		tasks []Task
	}{
		{"a chain of 40,000 reviewing tasks and the implementation task they need", chain},
		{"a ring of 40,000 reviewing tasks", ring},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			before := threadCPU(t)
			got := Unattested(Plan{Tasks: tc.tasks}, d)
			spent := threadCPU(t) - before
			if len(got) != 0 {
				t.Fatalf("Unattested(%s) = %.400v, want none: the chain attests each task", tc.name, got)
			}
			if spent > attestationBound {
				t.Fatalf("Unattested(%s) spent %v of its thread's CPU, want at most %v", tc.name, spent, attestationBound)
			}
			t.Logf("Unattested(%s) spent %v of its thread's CPU", tc.name, spent)
		})
	}
}
