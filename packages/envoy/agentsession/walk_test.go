package agentsession

import (
	"errors"
	"testing"
)

func TestTheWalkEndsAtTheProcessWithNoParent(t *testing.T) {
	t.Parallel()
	parents := map[int]int{40: 30, 30: 1, 1: 0}
	got, err := walk(40, func(pid int) (Process, int, error) {
		return Process{PID: pid, Comm: "p"}, parents[pid], nil
	})
	if err != nil || len(got) != 3 || got[0].PID != 40 || got[1].PID != 30 || got[2].PID != 1 {
		t.Fatalf("walk = %+v, %v; want 40, 30, 1", got, err)
	}
}

func TestTheWalkGoesToProcessOneAndStopsAtALoop(t *testing.T) {
	t.Parallel()
	reads := 0
	got, err := walk(1000, func(pid int) (Process, int, error) {
		reads++
		if pid == 6000 {
			return Process{PID: pid, Comm: "init"}, 0, nil
		}
		return Process{PID: pid, Comm: "p"}, pid + 1, nil
	})
	if err != nil || len(got) != 5001 || reads != 5001 {
		t.Fatalf("walk of 5001 processes = %d processes after %d reads, %v; want every one up to the process with no parent", len(got), reads, err)
	}
	for _, loop := range []struct {
		first   int
		parents map[int]int
	}{{7, map[int]int{7: 7}}, {40, map[int]int{40: 30, 30: 20, 20: 40}}} {
		got, err = walk(loop.first, func(pid int) (Process, int, error) {
			return Process{PID: pid, Comm: "p"}, loop.parents[pid], nil
		})
		if err == nil || len(got) != len(loop.parents) {
			t.Fatalf("walk of the loop %v = %d processes, %v; want each process once and an error", loop.parents, len(got), err)
		}
	}
}

func TestTheWalkKeepsWhatItReadBeforeAFailure(t *testing.T) {
	t.Parallel()
	gone := errors.New("no such process")
	got, err := walk(40, func(pid int) (Process, int, error) {
		if pid == 30 {
			return Process{}, 0, gone
		}
		return Process{PID: pid, Comm: "omp"}, 30, nil
	})
	if !errors.Is(err, gone) || len(got) != 1 || got[0].PID != 40 {
		t.Fatalf("walk = %+v, %v; want process 40 and the error", got, err)
	}
}
