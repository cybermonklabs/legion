package admit

import (
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTickStartsNoRunByFlow(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	flowQueue(t, db, acmeProject, "ACME-200", flowRepoA, "A")
	flowQueue(t, db, acmeProject, "ACME-201", flowRepoB, "B")
	tickThrough(t, db, a, "tick")
	if got, want := flowStarts(t, db, "ACME-200", "ACME-201"), []string{"ACME-201"}; !slices.Equal(got, want) {
		t.Fatalf("tick with room for both: got starts %v, want %v (repository without a target)", got, want)
	}
	flowPass(t, db, a, "event")
	if got, want := flowStarts(t, db, "ACME-200"), []string{"ACME-200"}; !slices.Equal(got, want) {
		t.Fatalf("event pass with room in A: got starts %v, want %v", got, want)
	}
}

func TestFlowTimerAtDeliveredAgeOut(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	clock := clocktest.New(fixedNow)
	a.UseClock(clock.Now)
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 1)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
	reports := make(chan time.Time, 4)
	waker, ok := any(a).(interface{ UseFlowWake(func(uint64, time.Time)) })
	if !ok {
		t.Fatal("delivery age-out: got no admission wake registration, want a pass at the delivery's deadline")
	}
	waker.UseFlowWake(func(_ uint64, due time.Time) { reports <- due })
	flowPass(t, db, a, "before-deadline")
	want := fixedNow.Add(23 * time.Hour)
	if got := testwait.Receive(t, "the committed pass's flow deadline", reports); !got.Equal(want) {
		t.Fatalf("first delivery age-out: got %s, want %s", got, want)
	}
	clock.Set(want)
	flowPass(t, db, a, "at-deadline")
	if got := testwait.Receive(t, "the committed pass after the delivery ages out", reports); !got.IsZero() {
		t.Fatalf("after age-out: got deadline %s, want none", got)
	}
}
