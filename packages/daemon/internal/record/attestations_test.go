package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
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
		must(t, records.MarkRunStarted(ctx, tx, planIssue, gen, planIssue, planGivenAt, true))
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
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt, false))
		must(t, records.MarkRetroStarted(ctx, tx, planIssue, 1, planGivenAt))
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt.Add(-time.Hour), true))
		if readPlan(t, tx, planIssue, 1).TaskAttestations {
			t.Fatal("marking an old run started changed its mode")
		}
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 2, planIssue, planGivenAt, true))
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

func TestParallelAttestersRequireTheirSourcesNotEachOthersReadHeads(t *testing.T) {
	t.Parallel()
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a", PassedHead: "a2"}, {Task: "b", PassedHead: "b1"},
		{Task: "t", Needs: []string{"a"}}, {Task: "r", Needs: []string{"a", "b"}},
		{Task: "z", Needs: []string{"t", "r"}}, {Task: "q", Needs: []string{"z"}},
		{Task: "d", Needs: []string{"a"}},
	}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"t": {{Position: 1, Role: "tester", Type: "testing"}},
		"r": {{Position: 1, Role: "reviewer", Type: "review"}},
		"z": {{Position: 1, Role: "tester", Type: "testing"}},
		"q": {{Position: 1, Role: "tester", Type: "testing"}},
		"d": {{Position: 1, Role: "implementer", Type: "implementation"}},
	}}
	evidence := []Attestation{
		{Task: "a", Attester: "t", Position: 1, SourceHead: "a2", ReadHead: "t2", Verdict: "pass"},
		{Task: "a", Attester: "r", Position: 1, SourceHead: "a2", ReadHead: "r2", Verdict: "pass"},
		{Task: "b", Attester: "r", Position: 1, SourceHead: "b1", ReadHead: "r2", Verdict: "pass"},
		{Task: "a", Attester: "z", Position: 1, SourceHead: "a2", ReadHead: "z2", Verdict: "pass"},
		{Task: "b", Attester: "z", Position: 1, SourceHead: "b1", ReadHead: "z2", Verdict: "pass"},
	}
	for _, tc := range []struct {
		task string
		want map[string]string
	}{
		{"t", map[string]string{}},
		{"r", map[string]string{}},
		{"z", map[string]string{"attestation:a:t:1": "t2", "attestation:a:r:1": "r2", "attestation:b:r:1": "r2"}},
		{"q", map[string]string{"attestation:a:t:1": "t2", "attestation:a:r:1": "r2", "attestation:b:r:1": "r2",
			"attestation:a:z:1": "z2", "attestation:b:z:1": "z2"}},
		{"d", map[string]string{"attestation:a:t:1": "t2", "attestation:a:r:1": "r2", "attestation:a:z:1": "z2"}},
	} {
		if got := p.NeededAttestationHeads(tc.task, evidence); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("task %s's ancestry fence = %v, want %v", tc.task, got, tc.want)
		}
	}
}

// R24's ancestry fence holds the attested heads of every implementing task a task builds on,
// including a reached through implementing d, but never a head of g, which reads f.
// The one-site control makes NeededAttestationHeads read the nearest implementations,
// plan.ImplementationsReached(p, p.NeedsOf(task)): f's fence then lacks attestation:a:t:1 and
// fails at the f's fence assertion.
func TestTheAncestryFenceIncludesAttestedHeadsBeyondImplementingNeeds(t *testing.T) {
	t.Parallel()
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a", PassedHead: "a2"}, {Task: "d", Needs: []string{"a"}, PassedHead: "d1"},
		{Task: "f", Needs: []string{"d"}, PassedHead: "f1"}, {Task: "t", Needs: []string{"a"}},
		{Task: "g", Needs: []string{"f"}},
	}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"d": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"f": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"t": {{Position: 1, Role: "tester", Type: "testing"}},
		"g": {{Position: 1, Role: "tester", Type: "testing"}},
	}}
	evidence := []Attestation{
		{Task: "a", Attester: "t", Position: 1, SourceHead: "a2", ReadHead: "t2", Verdict: "pass"},
		{Task: "d", Attester: "d", Position: 2, SourceHead: "d1", ReadHead: "d1", Verdict: "pass"},
		{Task: "f", Attester: "g", Position: 1, SourceHead: "f1", ReadHead: "g2", Verdict: "pass"},
	}
	want := map[string]string{"attestation:a:t:1": "t2", "attestation:d:d:2": "d1"}
	if got := p.NeededAttestationHeads("f", evidence); !reflect.DeepEqual(got, want) {
		t.Fatalf("f's fence = %v, want %v: every implementing task f builds on", got, want)
	}
	if got, want := p.NeededAttestationHeads("d", evidence), map[string]string{"attestation:a:t:1": "t2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("d's fence = %v, want %v: t's pass of a alone", got, want)
	}
}

func TestPlanTaskReadsRunRequiresItsStoredIdentityPlaceAndEntry(t *testing.T) {
	t.Parallel()
	st, records := migratedStore(t), NewStore()
	var current PlanTask
	var runs [6]Run
	inTx(t, st, func(tx pgx.Tx) {
		for _, at := range []struct {
			issue      string
			generation uint64
		}{{"LEGION-208", 2}, {"LEGION-208", 1}, {"LEGION-209", 2}} {
			owner, err := claim.NewToken("legion", at.issue, claim.RoleArchitect)
			must(t, err)
			v, tasks, steps := ownersPlan(at.issue, at.generation, 1, owner, planGivenAt)
			tasks = append(tasks, PlanTask{Issue: at.issue, Generation: at.generation, Task: "b", PlanVersion: 1,
				BlockText: "Build another widget.", State: TaskWaiting})
			steps = append(steps,
				PlanStep{Issue: at.issue, Generation: at.generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: at.issue, Generation: at.generation, Task: "b", Position: 2, Role: "reviewer", Type: "review"})
			putPlan(t, tx, v, tasks, steps)
		}
		for i, at := range []struct {
			issue      string
			generation uint64
			task       string
			place      TaskPlace
		}{
			{"LEGION-208", 2, "a", TaskPlace{Kind: PlaceStep, Position: 2}},
			{"LEGION-208", 2, "b", TaskPlace{Kind: PlaceStep, Position: 2}},
			{"LEGION-208", 1, "a", TaskPlace{Kind: PlaceStep, Position: 2}},
			{"LEGION-209", 2, "a", TaskPlace{Kind: PlaceStep, Position: 2}},
			{"LEGION-208", 2, "a", TaskPlace{Kind: PlaceStep, Position: 1}},
			{"LEGION-208", 2, "a", TaskPlace{Kind: PlaceMerge}},
		} {
			id := taskOf(t, tx, at.issue, at.generation, at.task).ID
			if i == 0 {
				must(t, records.MoveTask(t.Context(), tx, id, at.place, TaskRunning))
				current = taskOf(t, tx, at.issue, at.generation, at.task)
			}
			token, err := claim.NewToken("legion", at.issue, claim.RoleImplementer)
			must(t, err)
			begin := runStart(at.place.StepPlace(at.task), token, planGivenAt)
			begin.Entry = RunEntry{Entry: 7, Task: "Read the implementation."}
			run, err := records.StartRun(t.Context(), tx, id, at.place, begin)
			must(t, err)
			runs[i] = run
			end(t, tx, run.Ref)
		}
	})
	valid := runs[0]
	zeroRef, zeroID := valid, current
	zeroRef.Ref, zeroID.ID = StepRef{}, TaskID{}
	for _, tc := range []struct {
		name     string
		task     PlanTask
		run      Run
		position int
		entry    int64
		want     bool
	}{
		{"current run", current, valid, 2, 7, true},
		{"zero reference", current, zeroRef, 2, 7, false},
		{"zero task identity", zeroID, valid, 2, 7, false},
		{"zero reference and identity", zeroID, zeroRef, 2, 7, false},
		{"zero task and run", PlanTask{}, Run{}, 0, 0, false},
		{"another task", current, runs[1], 2, 7, false},
		{"earlier generation", current, runs[2], 2, 7, false},
		{"another issue", current, runs[3], 2, 7, false},
		{"another actual position", current, runs[4], 2, 7, false},
		{"another actual kind", current, runs[5], 2, 7, false},
		{"another payload position", current, valid, 1, 7, false},
		{"another payload entry", current, valid, 2, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.task.ReadsRun(tc.run, tc.position, tc.entry); got != tc.want {
				t.Fatalf("ReadsRun = %t, want %t for task %+v, run %+v, position %d and entry %d",
					got, tc.want, tc.task, tc.run, tc.position, tc.entry)
			}
		})
	}
}

// A task with no implementation step whose block names attests attests the inputs that selection
// stands for, and nothing else: e needs a and b and attests b alone; g needs a and h, a tester of b
// and c, and attests h, which stands for the inputs its own needs resolve to, b and c. A task that
// names none, f, attests every input its needs resolve to, as before attests existed. An implementing
// task's reviewer still attests its own task, whatever its block names. Selection narrows only what
// the step attests: e's join, and the inputs its completion reads, still hold a and b, the heads
// of every task it needs. The control is AttestedInputs with the selection taken out: e then
// attests a and b, and g a, b and c.
func TestAnAttestationOnlyTaskAttestsWhatItsAttestsSelectsAndJoinsEveryNeed(t *testing.T) {
	t.Parallel()
	implements := []PlanStep{{Position: 1, Role: "implementer", Type: "implementation"}}
	tests := []PlanStep{{Position: 1, Role: "tester", Type: "testing"}}
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a", State: TaskPassed, PassedHead: "a1"}, {Task: "b", State: TaskPassed, PassedHead: "b1"},
		{Task: "c", State: TaskPassed, PassedHead: "c1"},
		{Task: "d", Needs: []string{"a"}, Attests: []string{"a"}},
		{Task: "e", Needs: []string{"a", "b"}, Attests: []string{"b"}},
		{Task: "f", Needs: []string{"a", "b"}},
		{Task: "g", Needs: []string{"a", "h"}, Attests: []string{"h"}},
		{Task: "h", Needs: []string{"b", "c"}},
	}, Steps: map[string][]PlanStep{
		"a": implements, "b": implements, "c": implements,
		"d": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"e": tests, "f": tests, "g": tests, "h": tests,
	}}
	for _, tc := range []struct {
		task     string
		position int
		want     []string
	}{
		{"e", 1, []string{"b"}},
		{"g", 1, []string{"b", "c"}},
		{"f", 1, []string{"a", "b"}},
		{"d", 2, []string{"d"}},
	} {
		if got := p.AttestedInputs(tc.task, tc.position); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s's step %d attests %v, want %v", tc.task, tc.position, got, tc.want)
		}
	}
	if got := p.ImplementationInputs("e"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("e's implementation inputs = %v, want a and b, every task it needs", got)
	}
	joined, ready := p.JoinInputs("e")
	if want := map[string]string{"a": "a1", "b": "b1"}; !ready || !reflect.DeepEqual(joined, want) {
		t.Errorf("e's join = %v, %t; want %v, the head of each task it needs", joined, ready, want)
	}
	completion, ready := p.CompletionInputs("e", 1, nil)
	if want := map[string]string{"a": "a1", "b": "b1"}; !ready || !reflect.DeepEqual(completion, want) {
		t.Errorf("the inputs e's completion reads = %v, %t; want %v", completion, ready, want)
	}
}

// A step that attests its own task and stands between two of its implementation steps reads, where
// it runs in its place, the head of the implementation step before it (root R24): in task a,
// `implementer tester implementer reviewer`, the tester at step 2 reads h1, the commit step 1's row
// keeps, both before a's last implementation step passed and after an earlier pass of it left
// PassedHead at h0; its run again for a stale pass reads PassedHead; the reviewer after a's last
// implementation step reads PassedHead, as every such step did; and where step 1's row holds no
// commit, or a holds no row of step 1, the read is not ready. EarlierImplementation names step 1 for
// step 2 alone. The control is OwnReadOf without its `if earlier, ok :=
// p.EarlierImplementation(task, position); ok {` block: step 2 then reads PassedHead, and the first
// case fails with "the tester in its place before a's last implementation step passed: a's
// completion at step 2 reads map[], false; want map[a:h1]".
func TestAStepBetweenTwoImplementationStepsReadsTheHeadOfTheOneBeforeIt(t *testing.T) {
	t.Parallel()
	steps := []PlanStep{{Task: "a", Position: 1, Role: "implementer", Type: "implementation"}, {Task: "a", Position: 2, Role: "tester", Type: "testing"},
		{Task: "a", Position: 3, Role: "implementer", Type: "implementation"}, {Task: "a", Position: 4, Role: "reviewer", Type: "review"}}
	rows := []PhaseRow{{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: "h1"},
		{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 3, HandoffCommit: "h2"}}
	for _, tc := range []struct {
		name     string
		task     PlanTask
		position int
		rows     []PhaseRow
		want     map[string]string
	}{
		{"the tester in its place before a's last implementation step passed", PlanTask{Task: "a"}, 2, rows, map[string]string{"a": "h1"}},
		{"the tester in its place after an earlier pass of a's last implementation step", PlanTask{Task: "a", PassedHead: "h0"}, 2, rows, map[string]string{"a": "h1"}},
		{"the tester's run again for a stale pass", PlanTask{Task: "a", PassedHead: "h2", RerunsStale: true}, 2, rows, map[string]string{"a": "h2"}},
		{"the reviewer after a's last implementation step", PlanTask{Task: "a", PassedHead: "h2"}, 4, rows, map[string]string{"a": "h2"}},
		{"step 1's row holding no commit", PlanTask{Task: "a", PassedHead: "h0"}, 2, []PhaseRow{{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1}}, nil},
		{"no row of step 1", PlanTask{Task: "a", PassedHead: "h0"}, 2, rows[1:], nil},
	} {
		p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{tc.task}, Steps: map[string][]PlanStep{"a": steps}}
		got, ready := p.CompletionInputs("a", tc.position, tc.rows)
		if ready != (tc.want != nil) || tc.want != nil && !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: a's completion at step %d reads %v, %t; want %v", tc.name, tc.position, got, ready, tc.want)
		}
	}
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{{Task: "a"}}, Steps: map[string][]PlanStep{"a": steps}}
	for position := 1; position <= len(steps); position++ {
		earlier, ok := p.EarlierImplementation("a", position)
		if want := position == 2; ok != want || ok && earlier.Position != 1 {
			t.Errorf("the implementation step before a's step %d between two = %+v, %t; want step 1 for step 2 alone", position, earlier, ok)
		}
	}
}

// A task's attests is stored with its block (PutPlan) and read back by each read of the plan
// (Plan, PlansOf). A carry to a later generation copies it, whether the carry keeps the run or
// starts the plan again (CarryPlan), and a later version's write of the task replaces it. On each
// read, t, which needs a and b and attests b, attests b alone, and u, which names no attests,
// attests a and b. The control is a store that drops the column's value on any of these paths: t
// then attests a and b too.
func TestATasksAttestsPersistThroughEachReadAndBothCarries(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	version := func(n int) PlanVersion {
		return PlanVersion{Issue: planIssue, Generation: gen, Version: n, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt.Add(time.Duration(n) * time.Minute)}
	}
	tasksOf := func(n int, attests []string) []PlanTask {
		task := func(id string, needs, attests []string) PlanTask {
			return PlanTask{Issue: planIssue, Generation: gen, Task: id, PlanVersion: n, BlockText: "Task " + id + ".",
				Needs: needs, Attests: attests, State: TaskWaiting}
		}
		return []PlanTask{task("a", nil, nil), task("b", nil, nil), task("t", []string{"a", "b"}, attests), task("u", []string{"a", "b"}, nil)}
	}
	var steps []PlanStep
	for _, step := range []struct{ task, role, typ string }{{"a", "implementer", "implementation"}, {"b", "implementer", "implementation"},
		{"t", "tester", "testing"}, {"u", "tester", "testing"}} {
		steps = append(steps, PlanStep{Issue: planIssue, Generation: gen, Task: step.task, Position: 1, Role: step.role, Type: plan.Type(step.typ)})
	}
	requireAttests := func(t *testing.T, p *StoredPlan, where string, want []string) {
		t.Helper()
		if p == nil {
			t.Fatalf("%s holds no plan", where)
		}
		attester, _ := p.TaskOf("t")
		other, _ := p.TaskOf("u")
		if !reflect.DeepEqual(attester.Attests, want) || other.Attests != nil {
			t.Fatalf("%s: t attests %q and u %q, want %q and none", where, attester.Attests, other.Attests, want)
		}
		if got := p.AttestedInputs("t", 1); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: t's tester attests %v, want %v", where, got, want)
		}
		if got := p.AttestedInputs("u", 1); !reflect.DeepEqual(got, []string{"a", "b"}) {
			t.Errorf("%s: u's tester attests %v, want a and b, every task it needs", where, got)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		putPlan(t, tx, version(1), tasksOf(1, []string{"b"}), steps)
		must(t, records.MarkRunStarted(ctx, tx, planIssue, gen, planIssue, planGivenAt, true))
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+1, true))
		must(t, records.CarryRunRetro(ctx, tx, planIssue, gen, gen+1, planIssue))
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+2, false))
		must(t, records.MarkRunStarted(ctx, tx, planIssue, gen+2, planIssue, planGivenAt, true))
	})
	inTx(t, st, func(tx pgx.Tx) {
		requireAttests(t, readPlan(t, tx, planIssue, gen), "the plan as written", []string{"b"})
		plans, err := records.PlansOf(ctx, tx, []string{planIssue})
		must(t, err)
		requireAttests(t, plans[planIssue], "the plan PlansOf reads", []string{"b"})
		requireAttests(t, readPlan(t, tx, planIssue, gen+1), "the plan carried with its run", []string{"b"})
		requireAttests(t, readPlan(t, tx, planIssue, gen+2), "the plan carried to start again", []string{"b"})
		putPlan(t, tx, version(2), tasksOf(2, []string{"a"}), steps)
		requireAttests(t, readPlan(t, tx, planIssue, gen), "the plan after a later version", []string{"a"})
	})
}

// Before implementation, an own attester reads the head the branch preparation
// recorded. A missing head is not supplied by its report. A rerun reads PassedHead.
// Control: CompletionInputs without its `case OwnReadPrepared:` arm: steps 1 and 2 then read
// PassedHead, and the first row fails with "the initial read: step 1 reads map[], false; want
// authoritative head "prepared"".
func TestAnOwnAttesterBeforeImplementationReadsThePreparedBranchHead(t *testing.T) {
	t.Parallel()
	steps := []PlanStep{{Task: "a", Position: 1, Role: "critic", Type: "review"},
		{Task: "a", Position: 2, Role: "linter", Type: "testing"},
		{Task: "a", Position: 3, Role: "implementer", Type: "implementation"}}
	for _, tc := range []struct {
		name string
		task PlanTask
		want string
	}{
		{"the initial read", PlanTask{Task: "a", JoinedHead: "prepared"}, "prepared"},
		{"no prepared head", PlanTask{Task: "a"}, ""},
		{"in its place after earlier work", PlanTask{Task: "a", JoinedHead: "prepared", PassedHead: "old"}, "prepared"},
		{"running again", PlanTask{Task: "a", JoinedHead: "joined", PassedHead: "implemented", RerunsStale: true}, "implemented"},
	} {
		p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{tc.task}, Steps: map[string][]PlanStep{"a": steps}}
		for _, position := range []int{1, 2} {
			got, ready := p.CompletionInputs("a", position, nil)
			if ready != (tc.want != "") || ready && (len(got) != 1 || got["a"] != tc.want) {
				t.Errorf("%s: step %d reads %v, %t; want authoritative head %q", tc.name, position, got, ready, tc.want)
			}
		}
	}
}
