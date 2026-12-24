package admit

import (
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

func TestFlowPassReportsNextDeliveryExpiry(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	clock := clocktest.New(fixedNow)
	a.UseClock(clock.Now)
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 1)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
	reports := make(chan time.Time, 4)
	a.UseFlowWake(func(_ uint64, due time.Time) { reports <- due })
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

func TestFlowTimerAtDeliveredAgeOut(t *testing.T) {
	t.Parallel()
	const waiter = "ACME-200"
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	clock := clocktest.New(fixedNow)
	a.UseClock(clock.Now)
	flowSeedRuns(t, db, acmeProject, flowRepoA, 3, 3)
	if _, err := db.Exec(t.Context(), `update flow_runs set ended_at=$2, ended_by='done' where project=$1 and issue in ('FLOW-2','FLOW-3')`,
		acmeProject, fixedNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `update flow_runs set delivered_at=$2 where project=$1 and issue='FLOW-1'`,
		acmeProject, fixedNow.Add(-23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	flowQueue(t, db, acmeProject, waiter, flowRepoA, "A")
	reports := make(chan time.Time, 1)
	a.UseFlowWake(func(_ uint64, due time.Time) {
		select {
		case reports <- due:
		default:
		}
	})
	tickThrough(t, db, a, "tick")
	if got := flowStarts(t, db, waiter); len(got) != 0 {
		t.Fatalf("tick with room under the flow limit: got starts %v, want none", got)
	}
	due := testwait.Receive(t, "the wake armed by the committed tick", reports)
	if want := fixedNow.Add(time.Hour); !due.Equal(want) {
		t.Fatalf("armed wake: got %s, want %s, when the oldest delivery turns 24 hours old", due, want)
	}
	clock.Set(due)
	flowFactCommitsStart(t, db, a, intake.FlowDeadline{At: due}, waiter)
}
