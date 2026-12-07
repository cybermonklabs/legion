package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAttestationsSurvivePhaseClearsAndCarriedRuns(t *testing.T) {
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
	a := Attestation{Issue: planIssue, Generation: gen, Task: "a", Attester: "c", Position: 1, Entry: 2, Attempt: 3,
		SourceHead: "implementation-a", ReadHead: "joined-a", Verdict: "pass", Report: "test-report"}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		putPlan(t, tx, v, tasks, steps)
		must(t, records.MarkRunStarted(ctx, tx, planIssue, gen, planIssue, planGivenAt))
		must(t, records.SetPassedHead(ctx, tx, planIssue, gen, "a", a.SourceHead))
		must(t, records.SetJoinedHeads(ctx, tx, planIssue, gen, "c", a.ReadHead, map[string]string{"a": a.SourceHead}))
		must(t, records.PutAttestation(ctx, tx, a))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: planIssue, Role: "implementer", StepTask: "a", StepPlace: 1}))
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+1, true))
		must(t, records.CarryRunRetro(ctx, tx, planIssue, gen, gen+1, planIssue))
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+2, false))
	})
	inTx(t, st, func(tx pgx.Tx) {
		original := readPlan(t, tx, planIssue, gen)
		carried := readPlan(t, tx, planIssue, gen+1)
		fresh := readPlan(t, tx, planIssue, gen+2)
		for _, p := range []*StoredPlan{original, carried} {
			input, _ := p.TaskOf("a")
			reader, _ := p.TaskOf("c")
			if !p.TaskAttestations || input.State != TaskPassed || input.PassedHead != a.SourceHead || reader.JoinedHead != a.ReadHead || reader.JoinedInputs["a"] != a.SourceHead {
				t.Fatalf("the persisted pass or join was lost: %+v, %+v, mode %t", input, reader, p.TaskAttestations)
			}
		}
		got, err := records.Attestations(ctx, tx, planIssue, gen+1)
		must(t, err)
		want := a
		want.Generation++
		if !reflect.DeepEqual(got, []Attestation{want}) {
			t.Fatalf("carried evidence = %+v, want %+v", got, want)
		}
		if input, _ := fresh.TaskOf("a"); input.State != TaskWaiting || input.PassedHead != "" || fresh.TaskAttestations {
			t.Fatalf("an uncarried plan inherited its run: %+v", fresh)
		}
		got, err = records.Attestations(ctx, tx, planIssue, gen+2)
		must(t, err)
		if len(got) != 0 {
			t.Fatalf("fresh run inherited evidence: %+v", got)
		}
		stale := a
		stale.Attempt, stale.Entry, stale.Verdict = 2, 99, "fail"
		must(t, records.PutAttestation(ctx, tx, stale))
		got, err = records.Attestations(ctx, tx, planIssue, gen)
		must(t, err)
		if !reflect.DeepEqual(got, []Attestation{a}) {
			t.Fatalf("old attempt replaced passing evidence: %+v", got)
		}
	})
}

func TestAttestationModeIsChosenOncePerRun(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(planIssue)
		issue.Generation = 1
		must(t, records.PutIssue(ctx, tx, issue))
		putPlan(t, tx, v, tasks, steps)
		if readPlan(t, tx, planIssue, 1).TaskAttestations {
			t.Fatal("a missing run row enabled attestation")
		}
		must(t, records.MarkRetroStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt))
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt.Add(-time.Hour)))
		if readPlan(t, tx, planIssue, 1).TaskAttestations {
			t.Fatal("marking an old run started changed its mode")
		}
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 2, planIssue, planGivenAt))
		run, err := records.RunRetro(ctx, tx, planIssue, 2)
		must(t, err)
		if run == nil || !run.TaskAttestations {
			t.Fatalf("a new run did not select attestation: %+v", run)
		}
		must(t, records.CarryRunRetro(ctx, tx, planIssue, 1, 3, planIssue))
		run, err = records.RunRetro(ctx, tx, planIssue, 3)
		must(t, err)
		if run == nil || run.TaskAttestations {
			t.Fatalf("carrying an old run changed its mode: %+v", run)
		}
		plans, err := records.PlansOf(ctx, tx, []string{planIssue})
		must(t, err)
		if plans[planIssue] == nil || plans[planIssue].TaskAttestations {
			t.Fatalf("PlansOf disagrees with Plan: %+v", plans)
		}
	})
	if got := PhaseAt(Line(steps, false), TaskPlace{Kind: PlaceStep, Position: 2}, TaskPassed); got != phase.Done {
		t.Fatalf("a passed task's phase = %s, want done-like", got)
	}
	if TaskRunning.StepsPassed() || TaskWaiting.StepsPassed() || !TaskPassed.StepsPassed() || !TaskDone.StepsPassed() {
		t.Fatal("own-step readiness conflates running and passed work")
	}
}

func TestAttestationInputsFollowNonImplementingChainsAndExcludeAcceptance(t *testing.T) {
	t.Parallel()
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a"}, {Task: "b"}, {Task: "c", Needs: []string{"a", "b"}}, {Task: "d", Needs: []string{"a"}},
		{Task: "e", Needs: []string{"c", "a"}},
	}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "packager", Type: "implementation"}},
		"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"c": {{Position: 1, Role: "tester", Type: "testing"}, {Position: 2, Role: "reviewer", Type: "review"}, {Position: 3, Role: "acceptance", Type: "review", AgentKey: "owner"}},
		"d": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"e": {{Position: 1, Role: "tester", Type: "testing"}},
	}}
	if got := p.AttestedInputs("e", 1); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("chained inputs = %v, want each implementation input once", got)
	}
	if got := p.AttestedInputs("d", 2); !reflect.DeepEqual(got, []string{"d"}) {
		t.Fatalf("an implementing dependent's reviewer attested upstream work: %v", got)
	}
	if got := p.AttestedInputs("c", 3); len(got) != 0 {
		t.Fatalf("acceptance introduced an attestation/sign-off cycle: %v", got)
	}
	last, ok := StepOfPlace(p.Steps["a"], TaskPlace{Kind: PlaceRetro})
	if !ok || last.Position != 2 {
		t.Fatalf("the return target was not the last recorded implementation step: %+v", last)
	}
}

// The ancestry fence of a task that needs another holds the heads at which an attester beside or
// above it passed that input, and never the head of an attester that reads the task itself: in the
// plan c(a, b) tester, d(a) implementer reviewer, e(c, d) tester, d holds c's pass of a, neither c
// nor d can hold e's head, which is their own join, and e holds c's passes and d's own review.
func TestTheAncestryFenceHoldsNoHeadOfAnAttesterThatReadsTheTask(t *testing.T) {
	t.Parallel()
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a", PassedHead: "a2"}, {Task: "b", PassedHead: "b1"}, {Task: "c", Needs: []string{"a", "b"}},
		{Task: "d", Needs: []string{"a"}, PassedHead: "d1"}, {Task: "e", Needs: []string{"c", "d"}},
	}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"c": {{Position: 1, Role: "tester", Type: "testing"}},
		"d": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"e": {{Position: 1, Role: "tester", Type: "testing"}},
	}}
	evidence := []Attestation{
		{Task: "a", Attester: "c", Position: 1, SourceHead: "a2", ReadHead: "c2", Verdict: "pass"},
		{Task: "b", Attester: "c", Position: 1, SourceHead: "b1", ReadHead: "c2", Verdict: "pass"},
		{Task: "d", Attester: "d", Position: 2, SourceHead: "d1", ReadHead: "d1", Verdict: "pass"},
		{Task: "a", Attester: "e", Position: 1, SourceHead: "a2", ReadHead: "e1", Verdict: "pass"},
		{Task: "b", Attester: "e", Position: 1, SourceHead: "b1", ReadHead: "e1", Verdict: "pass"},
		{Task: "d", Attester: "e", Position: 1, SourceHead: "d1", ReadHead: "e1", Verdict: "pass"},
	}
	if got, want := p.NeededAttestationHeads("d", evidence), map[string]string{"attestation:a:c:1": "c2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("d's fence = %v, want %v: c's pass of a alone", got, want)
	}
	if got := p.NeededAttestationHeads("c", evidence); len(got) != 0 {
		t.Fatalf("c's fence = %v, want none: c and e both read c's head", got)
	}
	want := map[string]string{"attestation:a:c:1": "c2", "attestation:b:c:1": "c2", "attestation:d:d:2": "d1"}
	if got := p.NeededAttestationHeads("e", evidence); !reflect.DeepEqual(got, want) {
		t.Fatalf("e's fence = %v, want %v: c's passes and d's own review, never e's own", got, want)
	}
}
