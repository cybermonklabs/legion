package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A tester's evidence that waits on the check states, verdict "", is stored and reads back as it
// was written, and the decision of the states writes its pass or fail onto that same row: one row
// of the key, updated, not a second one. Its write queues nothing onto the outbox, so Dispatch
// never receives a pending attestation. A verdict outside pass, fail, read and "" is still
// refused.
func TestAPendingAttestationIsStoredAndItsDecisionUpdatesItsRow(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
	tasks[0].Needs, tasks[0].State = nil, TaskPassed
	tasks[0].Place = TaskPlace{Kind: PlaceStep, Position: 1}
	tasks = append(tasks, PlanTask{Issue: planIssue, Generation: gen, Task: "c", PlanVersion: 1, Needs: []string{"a"},
		State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}})
	steps = append(steps, PlanStep{Issue: planIssue, Generation: gen, Task: "c", Position: 1, Role: "tester", Type: "testing"})
	pending := Attestation{Issue: planIssue, Generation: gen, Task: "a", Attester: "c", Position: 1, Entry: 2, Attempt: 3,
		SourceHead: "implementation-a", ReadHead: "tested-c", Report: "test-report"}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		putPlan(t, tx, v, tasks, steps)
	})
	inTx(t, st, func(tx pgx.Tx) {
		queued := func() (n int) {
			t.Helper()
			must(t, tx.QueryRow(ctx, `select count(*) from outbox where issue = $1`, planIssue).Scan(&n))
			return n
		}
		before := queued()
		must(t, records.PutAttestation(ctx, tx, pending))
		if after := queued(); after != before {
			t.Fatalf("the pending attestation's write queued %d outbox rows, want none: Dispatch must not receive it", after-before)
		}
	})
	read := func() []Attestation {
		t.Helper()
		var got []Attestation
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			got, err = records.Attestations(ctx, tx, planIssue, gen)
			must(t, err)
		})
		return got
	}
	if got := read(); !reflect.DeepEqual(got, []Attestation{pending}) {
		t.Fatalf("the stored evidence = %+v, want the pending row %+v as written", got, pending)
	}

	decided := pending
	decided.Verdict = "fail"
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutAttestation(ctx, tx, decided)) })
	if got := read(); !reflect.DeepEqual(got, []Attestation{decided}) {
		t.Fatalf("the evidence after the decision = %+v, want the one row %+v", got, decided)
	}

	wrong := pending
	wrong.Verdict = "approved"
	inTx(t, st, func(tx pgx.Tx) {
		if err := records.PutAttestation(ctx, tx, wrong); err == nil {
			t.Fatalf("PutAttestation took the verdict %q, want it refused", wrong.Verdict)
		}
	})
	if got := read(); !reflect.DeepEqual(got, []Attestation{decided}) {
		t.Fatalf("the evidence after a refused write = %+v, want %+v", got, decided)
	}
}
