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

func TestTheWalkStopsAfterMaxHops(t *testing.T) {
	t.Parallel()
	reads := 0
	got, err := walk(1000, func(pid int) (Process, int, error) {
		reads++
		return Process{PID: pid, Comm: "p"}, pid + 1, nil
	})
	if err == nil || len(got) != MaxHops || reads != MaxHops {
		t.Fatalf("walk of an endless chain = %d processes after %d reads, %v; want %d and an error", len(got), reads, err, MaxHops)
	}
	loop := 0
	got, err = walk(7, func(pid int) (Process, int, error) {
		loop++
		return Process{PID: pid, Comm: "p"}, 7, nil
	})
	if err == nil || len(got) != MaxHops || loop != MaxHops {
		t.Fatalf("walk of a process that is its own parent = %d processes, %v; want %d and an error", len(got), err, MaxHops)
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
