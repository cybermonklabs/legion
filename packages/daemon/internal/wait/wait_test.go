package wait

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestUntilIsAWaitThatNamesItsMoment(t *testing.T) {
	at := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	err := Until(at, "tree LEGION-300 lingers past its deadline; member LEGION-301's production check is open")
	if !errors.Is(err, ErrWaiting) {
		t.Fatalf("errors.Is(Until, ErrWaiting) = false, want a wait")
	}
	if err.Error() != "tree LEGION-300 lingers past its deadline; member LEGION-301's production check is open" {
		t.Fatalf("Until message = %q", err.Error())
	}
	got, ok := UntilAt(err)
	if !ok || !got.Equal(at) {
		t.Fatalf("UntilAt(Until) = %s, %v; want %s, true", got, ok, at)
	}
	wrapped := fmt.Errorf("linger of LEGION-300: %w", err)
	if got, ok := UntilAt(wrapped); !ok || !got.Equal(at) {
		t.Fatalf("UntilAt of a wrapped Until = %s, %v; want %s, true", got, ok, at)
	}
	if !errors.Is(wrapped, ErrWaiting) {
		t.Fatalf("a wrapped Until is no longer a wait")
	}
	for name, other := range map[string]error{
		"a plain wait":      New("start waits for a turn"),
		"a formatted wait":  Errorf("start of %s waits", "LEGION-300"),
		"a failure":         errors.New("GitHub refused"),
		"a wrapped failure": fmt.Errorf("compare: %w", errors.New("GitHub refused")),
	} {
		if got, ok := UntilAt(other); ok || !got.IsZero() {
			t.Errorf("UntilAt(%s) = %s, %v; want the zero time and false", name, got, ok)
		}
	}
}

func TestARoutineWaitIsTheWaitItMarks(t *testing.T) {
	held := New("the project release holds every start until the daemon's next boot")
	routine := Routine(held)
	if !errors.Is(routine, ErrWaiting) || !errors.Is(routine, held) {
		t.Fatalf("a routine wait matches ErrWaiting %t and its own sentinel %t, want both", errors.Is(routine, ErrWaiting), errors.Is(routine, held))
	}
	if routine.Error() != held.Error() {
		t.Fatalf("a routine wait's message = %q, want the wait's, %q", routine.Error(), held.Error())
	}
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	parked := Routine(Until(at, "a delivery waits for its launch's turn"))
	if got, ok := UntilAt(parked); !ok || !got.Equal(at) {
		t.Fatalf("UntilAt of a routine Until = %s, %v; want %s, true", got, ok, at)
	}
	for name, err := range map[string]error{
		"a routine wait":                 routine,
		"a routine Until":                parked,
		"a routine wait wrapped with %w": fmt.Errorf("launch LEGION-209: %w", routine),
		"a routine wait joined":          errors.Join(routine),
		"a joined routine wait wrapped":  fmt.Errorf("retire LEGION-209: %w", errors.Join(parked)),
		"a wrapped routine wait wrapped": fmt.Errorf("outbox row 7: %w", fmt.Errorf("start: %w", routine)),
	} {
		if !OnlyRoutine(err) || !errors.Is(err, ErrWaiting) {
			t.Errorf("%s: OnlyRoutine = %t, a wait = %t; want both", name, OnlyRoutine(err), errors.Is(err, ErrWaiting))
		}
	}
	if joined := errors.Join(errors.New("the store did not answer"), routine); OnlyRoutine(joined) || !errors.Is(joined, ErrWaiting) {
		t.Errorf("a routine wait joined to a fault: OnlyRoutine = %t, a wait = %t; want a wait that is not routine: the fault beside it is no wait nobody has to act on",
			OnlyRoutine(joined), errors.Is(joined, ErrWaiting))
	}
	if got, ok := UntilAt(fmt.Errorf("retire LEGION-209: %w", errors.Join(parked))); !ok || !got.Equal(at) {
		t.Fatalf("UntilAt of a routine Until joined and wrapped = %s, %v; want %s, true", got, ok, at)
	}
	refusal := errors.New("the project release holds every pod of the project until the daemon's next boot")
	if marked := Routine(refusal); !OnlyRoutine(marked) || errors.Is(marked, ErrWaiting) || !errors.Is(marked, refusal) {
		t.Fatalf("a marked refusal is routine %t, a wait %t, the refusal %t; want routine, no wait, the refusal",
			OnlyRoutine(marked), errors.Is(marked, ErrWaiting), errors.Is(marked, refusal))
	}
}

func TestOnlyRoutineIsEveryErrorInTheChainMarked(t *testing.T) {
	held := Routine(New("the project release holds every start until the daemon's next boot"))
	parked := Routine(Until(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC), "a delivery waits for its launch's turn"))
	for name, err := range map[string]error{
		"a routine wait":                        held,
		"a routine wait wrapped with %w":        fmt.Errorf("launch LEGION-209: %w", held),
		"a routine wait joined":                 errors.Join(held),
		"a routine wait joined to another":      errors.Join(held, parked),
		"two routine waits joined and wrapped":  fmt.Errorf("retire LEGION-209: %w", errors.Join(fmt.Errorf("check: %w", held), parked)),
		"two routine waits wrapped with two %w": fmt.Errorf("%w; %w", held, parked),
	} {
		if !OnlyRoutine(err) {
			t.Errorf("OnlyRoutine(%s) = false, want true: every error in it is marked", name)
		}
	}
	for name, err := range map[string]error{
		"a routine wait joined to a failure":         errors.Join(held, errors.New("the store did not answer")),
		"a routine wait joined to a plain wait":      errors.Join(held, New("start waits for a turn")),
		"a wrapped routine wait joined to a failure": fmt.Errorf("retire LEGION-209: %w", errors.Join(errors.New("the store did not answer"), held)),
		"a routine wait and a failure with two %w":   fmt.Errorf("%w; %w", held, errors.New("the store did not answer")),
	} {
		if OnlyRoutine(err) {
			t.Errorf("OnlyRoutine(%s) = true, want false: a mark is in the chain, beside an error without one", name)
		}
	}
	for name, err := range map[string]error{
		"a plain wait":         New("start waits for a turn"),
		"a wrapped plain wait": fmt.Errorf("launch LEGION-209: %w", Errorf("start of %s waits", "LEGION-209")),
		"a plain Until":        Until(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC), "a delivery waits for its launch's turn"),
		"a failure":            errors.New("GitHub refused"),
		"nil":                  nil,
	} {
		if OnlyRoutine(err) {
			t.Errorf("OnlyRoutine(%s) = true, want false: nothing marked it", name)
		}
	}
}

func TestOnlyWaitsIsEveryErrorInTheChainAWait(t *testing.T) {
	t.Parallel()
	plain := New("the launch waits for what its spec reads to catch up")
	held := Routine(New("the project release holds every start until the daemon's next boot"))
	parked := Until(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC), "a delivery waits for its launch's turn")
	failure := errors.New("the store did not answer")
	for name, err := range map[string]error{
		"a plain wait":                     plain,
		"a plain wait wrapped with %w":     fmt.Errorf("launch LEGION-209: %w", plain),
		"a routine wait":                   held,
		"an Until":                         parked,
		"the wait sentinel wrapped":        fmt.Errorf("launch LEGION-209: %w", ErrWaiting),
		"a plain wait joined to a routine": errors.Join(plain, held),
		"three waits wrapped and joined":   fmt.Errorf("retire LEGION-209: %w", errors.Join(fmt.Errorf("check: %w", plain), held, parked)),
		"two waits with two %w":            fmt.Errorf("%w: %w", plain, held),
	} {
		if !OnlyWaits(err) {
			t.Errorf("OnlyWaits(%s) = false, want true: every error in it is a wait", name)
		}
	}
	for name, err := range map[string]error{
		"a plain wait joined to a failure":   errors.Join(plain, failure),
		"a plain wait and a failure with %w": fmt.Errorf("read the architect's issue LEGION-209: %w: %w", plain, failure),
		"a wrapped wait joined to a failure": fmt.Errorf("retire LEGION-209: %w", errors.Join(failure, fmt.Errorf("check: %w", plain))),
		"a failure":                          failure,
		"a failure wrapped with %w":          fmt.Errorf("launch LEGION-209: %w", failure),
		"nil":                                nil,
	} {
		if OnlyWaits(err) {
			t.Errorf("OnlyWaits(%s) = true, want false: an error in it is no wait", name)
		}
	}
	stopped := errors.New("the issue stopped before process creation")
	if named := errors.Join(plain, fmt.Errorf("spawn LEGION-209: %w", stopped)); !OnlyWaits(named, stopped) || OnlyWaits(named) {
		t.Errorf("a wait joined to an error the caller names: OnlyWaits with the name = %t, without = %t; want true, then false",
			OnlyWaits(named, stopped), OnlyWaits(named))
	}
	if beside := errors.Join(plain, stopped, failure); OnlyWaits(beside, stopped) {
		t.Errorf("OnlyWaits(a named error beside a failure) = true, want false: the failure is no wait")
	}
	if mixed := errors.Join(stopped, failure); OnlyWaits(errors.Join(plain, mixed), mixed) {
		t.Errorf("OnlyWaits(a wait joined to a named error that holds a failure) = true, want false: the failure is no wait")
	}
}

// errorList is an error of a type that cannot be compared, as errors.Join's own is.
type errorList []error

func (l errorList) Error() string { return errors.Join([]error(l)...).Error() }

func TestOnlyWaitsAnErrorNoTypeCanCompare(t *testing.T) {
	t.Parallel()
	uncomparable := errorList{errors.New("the store did not answer")}
	if OnlyWaits(uncomparable, uncomparable) {
		t.Errorf("OnlyWaits(an error of a type that cannot be compared) = true, want false")
	}
	plain := New("the launch waits for what its spec reads to catch up")
	if !OnlyWaits(errors.Join(plain), uncomparable) {
		t.Errorf("OnlyWaits(a wait, named beside an error that cannot be compared) = false, want true")
	}
}
