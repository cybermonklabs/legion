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
