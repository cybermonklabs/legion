package admit

import (
	"math/big"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

func TestFlowTickReportsNoAgeOutWake(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	clock := clocktest.New(fixedNow)
	a.UseClock(clock.Now)
	flowSeedRuns(t, db, acmeProject, flowRepoA, 2, 2)
	for issue, age := range map[string]time.Duration{"FLOW-1": 23 * time.Hour, "FLOW-2": 22 * time.Hour} {
		if _, err := db.Exec(t.Context(), `update flow_runs set delivered_at=$3 where project=$1 and issue=$2`,
			acmeProject, issue, fixedNow.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	reports := flowWakeReportsOf(a)
	first, next := fixedNow.Add(time.Hour), fixedNow.Add(2*time.Hour)
	clock.Set(first)
	seedFixtureRank(t, db, a)
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(db), "controller", "tick-at-age-out", intake.ControllerTick{},
		Handlers(record.NewStore(), acmeProject, a.engine, a)...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the tick at the first delivery's age-out: got %v with %v, want a committed fact", result.Refusal, err)
	}
	if got := reports.take(); len(got) != 0 {
		t.Fatalf("after a tick at the first delivery's age-out: got flow wake reports %v, want none", got)
	}
	flowPass(t, db, a, "event-at-age-out")
	if got := reports.take(); len(got) == 0 || slices.ContainsFunc(got, func(at time.Time) bool { return !at.Equal(next) }) {
		t.Fatalf("after an event pass at the first delivery's age-out: got flow wake reports %v, want each %s, the next delivery's age-out", got, next)
	}
}

func TestFlowPausedPassKeepsTheAgeOutWake(t *testing.T) {
	t.Parallel()
	const waiter = "ACME-200"
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	clock := clocktest.New(fixedNow)
	a.UseClock(clock.Now)
	flowSeedRuns(t, db, acmeProject, flowRepoA, 2, 2)
	for issue, age := range map[string]time.Duration{"FLOW-1": 23 * time.Hour, "FLOW-2": 22 * time.Hour} {
		if _, err := db.Exec(t.Context(), `update flow_runs set delivered_at=$3, ended_at=$4, ended_by='done' where project=$1 and issue=$2`,
			acmeProject, issue, fixedNow.Add(-age), fixedNow.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	reports := flowWakeReportsOf(a)
	flowQueue(t, db, acmeProject, waiter, flowRepoA, "A")
	tickThrough(t, db, a, "tick")
	if got := flowStarts(t, db, waiter); len(got) != 0 {
		t.Fatalf("tick with room under the flow limit: got starts %v, want none", got)
	}
	pause := pauseProjectAt(t, db, acmeProject, fixedNow)
	reports.take()
	first, second := fixedNow.Add(time.Hour), fixedNow.Add(2*time.Hour)
	ageOut := func(id string, at time.Time) []time.Time {
		t.Helper()
		clock.Set(at)
		seedFixtureRank(t, db, a)
		result, err := intake.ApplyFact(t.Context(), testpg.ForProject(db), "flow-deadline", id, intake.FlowDeadline{At: at},
			Handlers(record.NewStore(), acmeProject, a.engine, a)...)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply the flow deadline at %s while paused: got %v with %v, want a committed fact", at, result.Refusal, err)
		}
		if got := flowStarts(t, db, waiter); len(got) != 0 {
			t.Fatalf("flow deadline at %s while paused: got starts %v, want none", at, got)
		}
		return reports.take()
	}
	if got := ageOut("age-out-1", first); len(got) == 0 || slices.ContainsFunc(got, func(at time.Time) bool { return !at.Equal(second) }) {
		t.Fatalf("after the first delivery's age-out while paused: got flow wake reports %v, want each %s, the second delivery's age-out", got, second)
	}
	if got := ageOut("age-out-2", second); slices.ContainsFunc(got, func(at time.Time) bool { return !at.IsZero() && !at.After(second) }) {
		t.Fatalf("after the second delivery's age-out while paused: got flow wake reports %v, want none at or before %s", got, second)
	}
	endTestPause(t, db, pause, second)
	flowFactCommitsStart(t, db, a, intake.ProjectResumed{}, waiter)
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
	reports := flowWakeReportsOf(a)
	flowPass(t, db, a, "before-the-waiter")
	want := fixedNow.Add(time.Hour)
	armed := reports.take()
	if len(armed) == 0 || slices.ContainsFunc(armed, func(at time.Time) bool { return !at.Equal(want) }) {
		t.Fatalf("armed wake: got %v, want %s, when the oldest delivery turns 24 hours old", armed, want)
	}
	due := armed[len(armed)-1]
	flowQueue(t, db, acmeProject, waiter, flowRepoA, "A")
	tickThrough(t, db, a, "tick")
	if got := flowStarts(t, db, waiter); len(got) != 0 {
		t.Fatalf("tick with room under the flow limit: got starts %v, want none", got)
	}
	if got := reports.take(); len(got) != 0 {
		t.Fatalf("tick: got flow wake reports %v, want none, so the wake stays at %s", got, due)
	}
	clock.Set(due)
	flowFactCommitsStart(t, db, a, intake.FlowDeadline{At: due}, waiter)
}

func TestFlowDeadlinePassReadsTheLimitAfterTheAgeOut(t *testing.T) {
	t.Parallel()
	const waiter = "ACME-200"
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	clock := clocktest.New(fixedNow)
	a.UseClock(clock.Now)
	flowSeedRuns(t, db, acmeProject, flowRepoA, 3, 3)
	if _, err := db.Exec(t.Context(), `update flow_runs set ended_at=$2, ended_by='done' where project=$1 and issue='FLOW-3'`,
		acmeProject, fixedNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `update flow_runs set delivered_at=$2 where project=$1 and issue='FLOW-1'`,
		acmeProject, fixedNow.Add(-23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	reports := flowWakeReportsOf(a)
	flowPass(t, db, a, "before-the-waiter")
	armed := reports.take()
	if len(armed) == 0 {
		t.Fatalf("armed wake: got none, want %s, when the oldest delivery turns 24 hours old", fixedNow.Add(time.Hour))
	}
	due := armed[len(armed)-1]
	flowQueue(t, db, acmeProject, waiter, flowRepoA, "A")
	tickThrough(t, db, a, "tick")
	if got := flowStarts(t, db, waiter); len(got) != 0 {
		t.Fatalf("tick with 2 in flight under flow limit 3: got starts %v, want none", got)
	}
	clock.Set(due)
	applyFlowProofFact(t, db, a, intake.FlowDeadline{At: due})
	var holds, limit string
	if err := db.QueryRow(t.Context(), `select count(*)::text, coalesce(max(flow_limit),'') from admission_flow_entries
		where project=$1 and issue=$2 and kind='hold' and in_flight=2`, acmeProject, waiter).Scan(&holds, &limit); err != nil {
		t.Fatal(err)
	}
	if got := flowStarts(t, db, waiter); len(got) != 0 || holds != "1" || limit != "2" {
		t.Fatalf("deadline pass at the age-out, 2 in flight: got starts %v and %s hold entries at flow limit %q, want no start and one hold at flow limit 2, the limit after the delivery aged out", got, holds, limit)
	}
}

type flowWakeReports struct {
	mu  sync.Mutex
	got []time.Time
}

func flowWakeReportsOf(a *Admission) *flowWakeReports {
	r := &flowWakeReports{}
	a.UseFlowWake(func(_ uint64, due time.Time) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.got = append(r.got, due)
	})
	return r
}

func (r *flowWakeReports) take() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	got := r.got
	r.got = nil
	return got
}
