package record

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
		must(t, writeIssue(ctx, tx, records, issue))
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
		rows, err := tx.Query(ctx, `select payload from outbox where kind = $1 and issue = $2 order by id`,
			string(OutboxKindAttestationRecord), planIssue)
		must(t, err)
		var generations []uint64
		for rows.Next() {
			var payload []byte
			must(t, rows.Scan(&payload))
			var queued AttestationRecord
			must(t, json.Unmarshal(payload, &queued))
			generations = append(generations, queued.Generation)
		}
		must(t, rows.Err())
		if !slices.Equal(generations, []uint64{gen, gen + 1}) {
			t.Fatalf("the attestation rows queued are of generations %v, want %v: the write, then the carried copy, and none for the run not carried",
				generations, []uint64{gen, gen + 1})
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

// The boot queues the write onto Dispatch of each attestation an open issue of the project holds at
// its current generation that no queued row already writes: an attestation an earlier release
// wrote, which queued no row, reaches Dispatch without its step running again. An attestation of an
// earlier generation, of a done issue or of another project's issue is not queued, and a second
// boot while the first boot's row is still queued queues nothing more. Once that row has gone, a
// later boot queues it again, which Dispatch takes as the fact it holds.
func TestTheBootQueuesTheAttestationsOfOpenRuns(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	open, done, other := issueFixture(planIssue), issueFixture("LEGION-301"), issueFixture("OTHER-9")
	other.Project = "OTHER"
	earlier := func(issue Issue, generation uint64) Attestation {
		return Attestation{Issue: issue.Key, Generation: generation, Task: "a", Attester: "c", Position: 1, Entry: 2, Attempt: 1,
			SourceHead: "implementation-a", ReadHead: "joined-a", Verdict: "pass"}
	}
	// Each attestation's issue and generation holds a plan of tasks a and c, c's tester at place 1,
	// as an attestation's row requires (task_attestations' foreign key to its plan's tasks).
	seedPlan := func(tx pgx.Tx, key string, generation uint64) {
		v, tasks, steps := ownersPlan(key, generation, 1, planOwner, planGivenAt)
		tasks[0].Needs = nil
		tasks = append(tasks, PlanTask{Issue: key, Generation: generation, Task: "c", PlanVersion: 1, Needs: []string{"a"},
			State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}})
		steps = append(steps, PlanStep{Issue: key, Generation: generation, Task: "c", Position: 1, Role: "tester", Type: "testing"})
		putPlan(t, tx, v, tasks, steps)
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{open, done, other} {
			must(t, writeIssue(ctx, tx, records, issue))
		}
		_, err := tx.Exec(ctx, `update issues set phase = 'done' where key = $1`, done.Key)
		must(t, err)
		for _, plan := range []struct {
			key        string
			generation uint64
		}{{open.Key, open.Generation}, {open.Key, open.Generation - 1}, {done.Key, done.Generation}, {other.Key, other.Generation}} {
			seedPlan(tx, plan.key, plan.generation)
		}
		// What an earlier release wrote: the rows, and no outbox row for any of them.
		for _, a := range []Attestation{earlier(open, open.Generation), earlier(open, open.Generation-1), earlier(done, done.Generation), earlier(other, other.Generation)} {
			_, err := tx.Exec(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
				values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'')`, a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict)
			must(t, err)
		}
	})
	queuedKeys := func(tx pgx.Tx) []string {
		t.Helper()
		rows, err := tx.Query(ctx, `select issue, payload from outbox where kind = $1 order by id`, string(OutboxKindAttestationRecord))
		must(t, err)
		var keys []string
		for rows.Next() {
			var issue string
			var payload []byte
			must(t, rows.Scan(&issue, &payload))
			var queued AttestationRecord
			must(t, json.Unmarshal(payload, &queued))
			keys = append(keys, fmt.Sprintf("%s/%d/%s/%s/%d %s", issue, queued.Generation, queued.Task, queued.Attester, queued.Place, queued.Verdict))
		}
		must(t, rows.Err())
		return keys
	}
	want := []string{fmt.Sprintf("%s/%d/a/c/1 pass", open.Key, open.Generation)}
	inTx(t, st, func(tx pgx.Tx) {
		queued, err := records.QueueOpenAttestations(ctx, tx, open.Project)
		must(t, err)
		if got := queuedKeys(tx); queued != 1 || !slices.Equal(got, want) {
			t.Fatalf("the boot queued %d rows, %v, want the one attestation of the open issue's run, %v", queued, got, want)
		}
		again, err := records.QueueOpenAttestations(ctx, tx, open.Project)
		must(t, err)
		if got := queuedKeys(tx); again != 0 || !slices.Equal(got, want) {
			t.Fatalf("a second boot with the first boot's row still queued queued %d rows, %v, want none more", again, got)
		}
		_, err = tx.Exec(ctx, `delete from outbox where kind = $1`, string(OutboxKindAttestationRecord))
		must(t, err)
		later, err := records.QueueOpenAttestations(ctx, tx, open.Project)
		must(t, err)
		if got := queuedKeys(tx); later != 1 || !slices.Equal(got, want) {
			t.Fatalf("a later boot, once the row had gone, queued %d rows, %v, want %v again", later, got, want)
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
		must(t, writeIssue(ctx, tx, records, issue))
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

// A testing or review step that comes before its task's last implementation step attests no
// input: the task's own passed head is recorded only at that implementation step, so its completion
// is taken with the task's joined inputs alone. The steps after it attest the task's own work. In
// `critic implementer reviewer`, a plan the validator takes, the critic's completion is ready while
// the task has no passed head, and the reviewer's waits for it. The fault: the critic attested its
// own task, whose passed head is empty, so every completion of it was refused
// ATTESTATION_INPUT_RUNNING and the task stalled at its first step (its control: AttestedInputs
// answering the task itself for every attesting step of an implementing task).
func TestAStepBeforeTheLastImplementationStepAttestsNothing(t *testing.T) {
	t.Parallel()
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{{Task: "a"}}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "critic", Type: "review"}, {Position: 2, Role: "implementer", Type: "implementation"},
			{Position: 3, Role: "reviewer", Type: "review"}},
	}}
	if got := p.AttestedInputs("a", 1); len(got) != 0 {
		t.Fatalf("the critic before the implementer attests %v, want nothing", got)
	}
	if _, ready := p.CompletionInputs("a", 1); !ready {
		t.Fatal("the critic's completion before the implementer is not ready, want it ready with the task's joined inputs")
	}
	if got := p.AttestedInputs("a", 3); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("the reviewer after the implementer attests %v, want its own task a", got)
	}
	if _, ready := p.CompletionInputs("a", 3); ready {
		t.Fatal("the reviewer's completion is ready with no passed head of a, want it to wait for the implementation's pass")
	}
}

func TestGateRejoinAddsCapturedHeadsOnlyToTheJoin(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a", State: TaskDone, PassedHead: "ha", JoinedHead: "ha"},
		{Task: "b", State: TaskDone, Needs: []string{"a"}, PassedHead: "hb", JoinedHead: "hb"},
		{Task: "c", State: TaskRunning, Needs: []string{"a", "b"}, JoinedHead: "hc", JoinedInputs: map[string]string{"a": "ha", "b": "hb"}},
	}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"b": {{Position: 1, Role: "tester", Type: "testing"}},
		"c": {{Position: 1, Role: "tester", Type: "testing"}},
	}}
	first, ready := p.JoinInputs("c")
	if want := map[string]string{"a": "ha", "b": "hb"}; !ready || !reflect.DeepEqual(first, want) {
		t.Fatalf("the first join's inputs = %v, ready %t; want %v, ready", first, ready, want)
	}
	evidence := []Attestation{{Task: "a", Attester: "b", Position: 1, SourceHead: "ha", ReadHead: head, Verdict: "pass"}}
	read, ready := p.ReadInputs("c", evidence)
	if want := map[string]string{"a": "ha", "b": "hb", "attestation:a:b:1": head}; !ready || !reflect.DeepEqual(read, want) {
		t.Fatalf("the current read's inputs = %v, ready %t; want %v, ready", read, ready, want)
	}
	p.Tasks[2].JoinedInputs = SetGateJoinSnapshot(p.Tasks[2].JoinedInputs, read, "hc", 3)
	work, ready := p.workInputs("c")
	if want := map[string]string{"a": "ha", "b": "hb"}; !ready || !reflect.DeepEqual(work, want) {
		t.Fatalf("work inputs after capture = %v, ready %t; want %v, ready", work, ready, want)
	}
	joined, ready := p.JoinInputs("c")
	if want := map[string]string{"a": "ha", "b": "hb", "attestation:a:b:1": head}; !ready || !reflect.DeepEqual(joined, want) {
		t.Fatalf("the captured join's inputs = %v, ready %t; want %v, ready", joined, ready, want)
	}
	completion, ready := p.CompletionInputs("c", 1)
	if want := map[string]string{"a": "ha", "b": "hb"}; !ready || !reflect.DeepEqual(completion, want) {
		t.Fatalf("completion's inputs = %v, ready %t; want %v, ready", completion, ready, want)
	}
	readAgain, ready := p.ReadInputs("c", evidence)
	if want := map[string]string{"a": "ha", "b": "hb", "attestation:a:b:1": head}; !ready || !reflect.DeepEqual(readAgain, want) {
		t.Fatalf("the current ancestry read after capture = %v, ready %t; want %v, ready", readAgain, ready, want)
	}
}

func TestGateSnapshotSurvivesPersistedCoverageReplacement(t *testing.T) {
	t.Parallel()
	const attestedHead = "1111111111111111111111111111111111111111"
	st, records := migratedStore(t), NewStore()
	ctx := context.Background()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
	old := map[string]string{
		"b":                              "old-coverage",
		"head:a":                         "old-head",
		"attestation:b:test:1":           "old-attestation",
		"gate-join:@head":                "task-head",
		"gate-join:@generation":          "3",
		"gate-join:b":                    "captured-work",
		"gate-join:attestation:b:test:1": attestedHead,
		"gate-need:attestation:b:test:1": attestedHead,
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		putPlan(t, tx, v, tasks, steps)
		must(t, records.SetJoinedHeads(ctx, tx, planIssue, gen, "a", "old-head", old))
	})
	inTx(t, st, func(tx pgx.Tx) {
		task, ok := readPlan(t, tx, planIssue, gen).TaskOf("a")
		if !ok {
			t.Fatal("persisted plan has no task a")
		}
		covered := map[string]string{
			"b":                    "new-coverage",
			"head:a":               "new-head",
			"read:a":               "new-digest",
			"attestation:b:test:1": "new-attestation",
		}
		CopyGateJoinSnapshot(covered, task.JoinedInputs)
		must(t, records.SetJoinedHeads(ctx, tx, planIssue, gen, "a", "new-head", covered))
	})
	inTx(t, st, func(tx pgx.Tx) {
		task, ok := readPlan(t, tx, planIssue, gen).TaskOf("a")
		if !ok {
			t.Fatal("persisted plan has no task a")
		}
		want := map[string]string{
			"b":                              "new-coverage",
			"head:a":                         "new-head",
			"read:a":                         "new-digest",
			"attestation:b:test:1":           "new-attestation",
			"gate-join:@head":                "task-head",
			"gate-join:@generation":          "3",
			"gate-join:b":                    "captured-work",
			"gate-join:attestation:b:test:1": attestedHead,
			"gate-need:attestation:b:test:1": attestedHead,
		}
		if task.JoinedHead != "new-head" || !reflect.DeepEqual(task.JoinedInputs, want) {
			t.Fatalf("persisted replacement = head %q, inputs %v; want head %q, inputs %v",
				task.JoinedHead, task.JoinedInputs, "new-head", want)
		}
		snapshot, head, has := GateJoinSnapshot(task.JoinedInputs)
		if want := map[string]string{"b": "captured-work", "attestation:b:test:1": attestedHead}; !has || head != "task-head" || !reflect.DeepEqual(snapshot, want) {
			t.Fatalf("persisted snapshot = %v, head %q, present %t; want %v at task-head", snapshot, head, has, want)
		}
		if got, want := GateJoinHeads(task.JoinedInputs), map[string]string{"attestation:b:test:1": attestedHead}; !reflect.DeepEqual(got, want) {
			t.Fatalf("persisted join heads = %v, want %v", got, want)
		}
	})
}

func TestGateJoinSnapshotReplacesInputsAndCanReturnToEarlierHeads(t *testing.T) {
	t.Parallel()
	const (
		headA = "1111111111111111111111111111111111111111"
		headB = "2222222222222222222222222222222222222222"
		old   = "3333333333333333333333333333333333333333"
		newer = "4444444444444444444444444444444444444444"
	)
	original := map[string]string{"b": "coverage", "head:a": "covered-head", "read:a": "digest"}
	if snapshot, head, has := GateJoinSnapshot(original); has || head != "" || len(snapshot) != 0 {
		t.Fatalf("ordinary coverage has a gate snapshot: %v, head %q, present %t", snapshot, head, has)
	}
	st, records := migratedStore(t), NewStore()
	ctx := context.Background()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		putPlan(t, tx, v, tasks, steps)
		must(t, records.SetJoinedHeads(ctx, tx, planIssue, gen, "a", "covered-head", original))
	})
	previous := original
	for _, tc := range []struct {
		name         string
		head         string
		inputs       map[string]string
		wantJoined   map[string]string
		wantSnapshot map[string]string
		wantHeads    map[string]string
	}{
		{
			name: "first A", head: "task-A",
			inputs: map[string]string{"b": "work-A", "attestation:b:test:1": headA, "attestation:b:old:1": old},
			wantJoined: map[string]string{
				"b": "coverage", "head:a": "covered-head", "read:a": "digest",
				"gate-join:@head": "task-A", "gate-join:@generation": "3", "gate-join:b": "work-A",
				"gate-join:attestation:b:test:1": headA, "gate-need:attestation:b:test:1": headA,
				"gate-join:attestation:b:old:1": old, "gate-need:attestation:b:old:1": old,
			},
			wantSnapshot: map[string]string{"b": "work-A", "attestation:b:test:1": headA, "attestation:b:old:1": old},
			wantHeads:    map[string]string{"attestation:b:test:1": headA, "attestation:b:old:1": old},
		},
		{
			name: "then B", head: "task-B",
			inputs: map[string]string{"b": "work-B", "attestation:b:test:1": headB, "attestation:b:new:2": newer},
			wantJoined: map[string]string{
				"b": "coverage", "head:a": "covered-head", "read:a": "digest",
				"gate-join:@head": "task-B", "gate-join:@generation": "3", "gate-join:b": "work-B",
				"gate-join:attestation:b:test:1": headB, "gate-need:attestation:b:test:1": headB,
				"gate-join:attestation:b:new:2": newer, "gate-need:attestation:b:new:2": newer,
			},
			wantSnapshot: map[string]string{"b": "work-B", "attestation:b:test:1": headB, "attestation:b:new:2": newer},
			wantHeads:    map[string]string{"attestation:b:test:1": headB, "attestation:b:new:2": newer},
		},
		{
			name: "back to A", head: "task-A",
			inputs: map[string]string{"b": "work-A", "attestation:b:test:1": headA, "attestation:b:old:1": old},
			wantJoined: map[string]string{
				"b": "coverage", "head:a": "covered-head", "read:a": "digest",
				"gate-join:@head": "task-A", "gate-join:@generation": "3", "gate-join:b": "work-A",
				"gate-join:attestation:b:test:1": headA, "gate-need:attestation:b:test:1": headA,
				"gate-join:attestation:b:old:1": old, "gate-need:attestation:b:old:1": old,
			},
			wantSnapshot: map[string]string{"b": "work-A", "attestation:b:test:1": headA, "attestation:b:old:1": old},
			wantHeads:    map[string]string{"attestation:b:test:1": headA, "attestation:b:old:1": old},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				task, ok := readPlan(t, tx, planIssue, gen).TaskOf("a")
				if !ok {
					t.Fatal("persisted plan has no task a")
				}
				if !reflect.DeepEqual(task.JoinedInputs, previous) {
					t.Fatalf("previous joined inputs = %v, want %v", task.JoinedInputs, previous)
				}
				next := SetGateJoinSnapshot(task.JoinedInputs, tc.inputs, tc.head, gen)
				if !reflect.DeepEqual(task.JoinedInputs, previous) {
					t.Fatalf("setting the snapshot changed its source: %v, want %v", task.JoinedInputs, previous)
				}
				if !reflect.DeepEqual(next, tc.wantJoined) {
					t.Fatalf("joined inputs = %v, want %v", next, tc.wantJoined)
				}
				must(t, records.SetJoinedHeads(ctx, tx, planIssue, gen, "a", tc.head, next))
			})
			inTx(t, st, func(tx pgx.Tx) {
				task, ok := readPlan(t, tx, planIssue, gen).TaskOf("a")
				if !ok {
					t.Fatal("persisted plan has no task a")
				}
				if task.JoinedHead != tc.head || !reflect.DeepEqual(task.JoinedInputs, tc.wantJoined) {
					t.Fatalf("persisted join = head %q, inputs %v; want head %q, inputs %v",
						task.JoinedHead, task.JoinedInputs, tc.head, tc.wantJoined)
				}
				snapshot, head, has := GateJoinSnapshot(task.JoinedInputs)
				if !has || head != tc.head || !reflect.DeepEqual(snapshot, tc.wantSnapshot) {
					t.Fatalf("snapshot = %v, head %q, present %t; want %v at %q", snapshot, head, has, tc.wantSnapshot, tc.head)
				}
				if got := GateJoinHeads(task.JoinedInputs); !reflect.DeepEqual(got, tc.wantHeads) {
					t.Fatalf("join heads = %v, want %v", got, tc.wantHeads)
				}
			})
		})
		previous = tc.wantJoined
	}
}

func TestEmptyGateSnapshotClearsEarlierCapturedInputs(t *testing.T) {
	t.Parallel()
	joined := map[string]string{
		"a":                              "coverage",
		"gate-join:@head":                "old-head",
		"gate-join:@generation":          "2",
		"gate-join:a":                    "old-work",
		"gate-join:attestation:a:test:1": "1111111111111111111111111111111111111111",
		"gate-need:attestation:a:test:1": "1111111111111111111111111111111111111111",
	}
	got := SetGateJoinSnapshot(joined, nil, "new-head", 3)
	if want := map[string]string{"a": "coverage", "gate-join:@head": "new-head", "gate-join:@generation": "3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("empty replacement = %v, want %v", got, want)
	}
	snapshot, head, has := GateJoinSnapshot(got)
	if !has || head != "new-head" || len(snapshot) != 0 {
		t.Fatalf("empty snapshot = %v, head %q, present %t; want an empty snapshot at new-head", snapshot, head, has)
	}
	if heads := GateJoinHeads(got); len(heads) != 0 {
		t.Fatalf("empty snapshot retained join heads: %v", heads)
	}
	if got, want := SetGateJoinSnapshot(nil, nil, "first-head", 3), map[string]string{"gate-join:@head": "first-head", "gate-join:@generation": "3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("initial empty snapshot = %v, want %v", got, want)
	}
}

func TestGateSnapshotMarkerConversion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stored map[string]string
		want   GateSnapshot
	}{
		{"absent", map[string]string{"work": "coverage"}, GateSnapshot{}},
		{"empty head and inputs", map[string]string{"gate-join:@head": "", "gate-join:@generation": "0"},
			GateSnapshot{Present: true, Generation: 0, Compared: map[string]string{}, Needed: map[string]string{}}},
		{"empty head with inputs", map[string]string{"gate-join:@head": "", "gate-join:@generation": "7",
			"gate-join:attestation:a:t:1": "head", "gate-need:attestation:a:t:1": "head"},
			GateSnapshot{Present: true, Generation: 7, Compared: map[string]string{"attestation:a:t:1": "head"},
				Needed: map[string]string{"attestation:a:t:1": "head"}}},
		{"partial coverage", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-join:work": "work-head", "gate-join:attestation:a:t:1": "covered",
			"gate-join:attestation:b:t:1": "missing", "gate-need:attestation:b:t:1": "missing"},
			GateSnapshot{Present: true, Head: "task", Generation: 7,
				Compared: map[string]string{"work": "work-head", "attestation:a:t:1": "covered", "attestation:b:t:1": "missing"},
				Needed:   map[string]string{"attestation:b:t:1": "missing"}}},
		{"all attestation heads needed", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-join:work": "work-head", "gate-join:attestation:a:t:1": "first",
			"gate-join:attestation:b:t:1": "second", "gate-need:attestation:a:t:1": "first",
			"gate-need:attestation:b:t:1": "second"},
			GateSnapshot{Present: true, Head: "task", Generation: 7,
				Compared: map[string]string{"work": "work-head", "attestation:a:t:1": "first", "attestation:b:t:1": "second"},
				Needed:   map[string]string{"attestation:a:t:1": "first", "attestation:b:t:1": "second"}}},
		{"all attestation heads covered", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-join:attestation:a:t:1": "first"},
			GateSnapshot{Present: true, Head: "task", Generation: 7,
				Compared: map[string]string{"attestation:a:t:1": "first"}, Needed: map[string]string{}}},
		{"task work and attestation keys", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-join:upstream-1": "work", "gate-join:work:upstream-1": "joined",
			"gate-join:attestation:upstream-1:reviewer:2": "attested",
			"gate-need:attestation:upstream-1:reviewer:2": "attested"},
			GateSnapshot{Present: true, Head: "task", Generation: 7,
				Compared: map[string]string{"upstream-1": "work", "work:upstream-1": "joined",
					"attestation:upstream-1:reviewer:2": "attested"},
				Needed: map[string]string{"attestation:upstream-1:reviewer:2": "attested"}}},
		{"missing head", map[string]string{"gate-join:@generation": "7"}, GateSnapshot{}},
		{"missing generation", map[string]string{"gate-join:@head": "task"}, GateSnapshot{}},
		{"malformed generation", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "x"}, GateSnapshot{}},
		{"noncanonical generation", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "07"}, GateSnapshot{}},
		{"negative generation", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "-1"}, GateSnapshot{}},
		{"overflow generation", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "9223372036854775808"}, GateSnapshot{}},
		{"unknown reserved marker", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-join:@bogus": "value"}, GateSnapshot{}},
		{"empty compared key", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-join:": "value"}, GateSnapshot{}},
		{"uncaptured needed head", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-need:attestation:a:t:1": "head"}, GateSnapshot{}},
		{"mismatched needed head", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-join:attestation:a:t:1": "a", "gate-need:attestation:a:t:1": "b"}, GateSnapshot{}},
		{"non-attestation needed", map[string]string{"gate-join:@head": "task", "gate-join:@generation": "7",
			"gate-join:work": "a", "gate-need:work": "a"}, GateSnapshot{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			coverage, got := SplitGateSnapshot(tc.stored)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decoded snapshot = %#v, want %#v", got, tc.want)
			}
			for key := range coverage {
				if strings.HasPrefix(key, "gate-join:") || strings.HasPrefix(key, "gate-need:") {
					t.Fatalf("reserved marker %q was returned as coverage", key)
				}
			}
			if !tc.want.Present {
				if _, _, present := GateJoinSnapshot(tc.stored); present || GateJoinGenerationMatches(tc.stored, 7) || len(GateJoinHeads(tc.stored)) != 0 {
					t.Fatalf("malformed capture remained visible through the record helpers: %v", tc.stored)
				}
			}
			if tc.want.Present {
				if encoded := PutGateSnapshot(coverage, got); !reflect.DeepEqual(encoded, tc.stored) {
					t.Fatalf("re-encoded markers = %v, want %v", encoded, tc.stored)
				}
			}
		})
	}
}

func TestGateJoinGenerationMatchesRejectsEarlierGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		joined     map[string]string
		generation uint64
		want       bool
	}{
		{"current generation", map[string]string{"gate-join:@head": "task-head", "gate-join:@generation": "3"}, 3, true},
		{"previous generation", map[string]string{"gate-join:@head": "task-head", "gate-join:@generation": "2"}, 3, false},
		{"missing generation", map[string]string{"gate-join:@head": "task-head"}, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := GateJoinGenerationMatches(tc.joined, tc.generation); got != tc.want {
				t.Fatalf("generation %d matches %v = %t, want %t", tc.generation, tc.joined, got, tc.want)
			}
		})
	}
}

func TestGateSnapshotDoesNotChangeImplementerCompletionInputs(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a", State: TaskDone, PassedHead: "a-new"},
		{Task: "c", State: TaskRunning, Needs: []string{"a"}, PassedHead: "c-pass", JoinedInputs: map[string]string{
			"a": "a-at-first-join", "head:c": "c-head", "read:c": "read-digest", "attestation:a:b:1": "old-attestation",
		}},
	}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"c": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
	}}
	for _, stage := range []string{"before capture", "after capture"} {
		t.Run(stage, func(t *testing.T) {
			if stage == "after capture" {
				p.Tasks[1].JoinedInputs = SetGateJoinSnapshot(p.Tasks[1].JoinedInputs,
					map[string]string{"a": "a-new", "attestation:a:b:1": head}, "c-head", 3)
			}
			for _, tc := range []struct {
				position int
				want     map[string]string
			}{
				{1, map[string]string{"a": "a-at-first-join"}},
				{2, map[string]string{"a": "a-at-first-join", "c": "c-pass"}},
			} {
				got, ready := p.CompletionInputs("c", tc.position)
				if !ready || !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("step %d completion = %v, ready %t; want %v, ready", tc.position, got, ready, tc.want)
				}
			}
		})
	}
}

func TestGateJoinHeadsKeepsOnlyFullCommitIDs(t *testing.T) {
	t.Parallel()
	const (
		sha1   = "0123456789abcdef0123456789abcdef01234567"
		sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	joined := map[string]string{
		"gate-need:attestation:a:test:1":    sha1,
		"gate-need:attestation:b:review:2":  sha256,
		"gate-join:attestation:c:test:1":    sha1,
		"attestation:d:test:1":              sha256,
		"gate-need:attestation:branch:t:1":  "main",
		"gate-need:attestation:ref:t:1":     "refs/heads/main",
		"gate-need:attestation:tag:t:1":     "refs/tags/v1",
		"gate-need:attestation:expr:t:1":    "HEAD~1",
		"gate-need:attestation:short:t:1":   "0123456",
		"gate-need:attestation:39:t:1":      "0123456789abcdef0123456789abcdef0123456",
		"gate-need:attestation:41:t:1":      "0123456789abcdef0123456789abcdef012345678",
		"gate-need:attestation:63:t:1":      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde",
		"gate-need:attestation:65:t:1":      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0",
		"gate-need:attestation:upper:t:1":   "0123456789abcdef0123456789abcdef0123456A",
		"gate-need:attestation:nonhex:t:1":  "0123456789abcdef0123456789abcdef0123456g",
		"gate-need:attestation:space:t:1":   " 123456789abcdef0123456789abcdef01234567",
		"gate-need:attestation:newline:t:1": "0123456789abcdef0123456789abcdef0123456\n",
		"gate-need:attestation:empty:t:1":   "",
	}
	joined["gate-join:@head"], joined["gate-join:@generation"] = "task", "3"
	for key, head := range joined {
		if strings.HasPrefix(key, "gate-need:") {
			joined["gate-join:"+strings.TrimPrefix(key, "gate-need:")] = head
		}
	}
	want := map[string]string{"attestation:a:test:1": sha1, "attestation:b:review:2": sha256}
	if got := GateJoinHeads(joined); !reflect.DeepEqual(got, want) {
		t.Fatalf("join heads = %v, want only full commit IDs %v", got, want)
	}
	if got := GateJoinHeads(map[string]string{
		"gate-need:attestation:a:test:1": "main",
		"gate-join:attestation:b:test:1": sha1,
	}); len(got) != 0 {
		t.Fatalf("invalid and non-need entries produced join heads: %v", got)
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

// The engine writes beside a read's digest the inputs the read compared (ReadComparedKey), and
// ReadCompared reads them back only while their digest is the one that stands beside them. A
// digest-only read names the inputs its answer found, beside its own head, where their digest is the
// read's; a later read's digest, a digest-only read whose found inputs have another digest, or a
// value that names no inputs gives none. A daemon that reads only the digest reads the row the engine
// writes as it reads a digest-only one: the read stands by its digest (ReadStands), and the new key,
// under the read's prefix, is no input of the implementer's completion (CompletionInputs).
func TestAReadNamesTheInputsItComparedBesideTheirDigest(t *testing.T) {
	t.Parallel()
	compared := map[string]string{"a": "ha"}
	written := map[string]string{"head:b": "hb", "a": "ha",
		ReadInputsKey("b"): ReadInputsDigest(compared), ReadComparedKey("b"): ReadComparedValue(compared)}
	p := &StoredPlan{TaskAttestations: true, Tasks: []PlanTask{
		{Task: "a", State: TaskPassed, PassedHead: "ha"},
		{Task: "b", Needs: []string{"a"}, PassedHead: "hb", JoinedHead: "hb", JoinedInputs: written},
	}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
	}}
	if got, ok := ReadCompared(written, "b"); !ok || !reflect.DeepEqual(got, compared) {
		t.Fatalf("ReadCompared of the row the engine writes = %v, %t; want %v", got, ok, compared)
	}
	b, _ := p.TaskOf("b")
	if !p.ReadStands(b, nil) {
		t.Fatalf("the read of b does not stand by its digest on the row the engine writes, as a daemon that reads only the digest reads it")
	}
	if got, ok := p.CompletionInputs("b", 1); !ok || !reflect.DeepEqual(got, compared) {
		t.Fatalf("b's completion inputs = %v, %t; want %v: the inputs a read compared are no input of the completion", got, ok, compared)
	}
	digestOnly := map[string]string{"head:b": "hb", "a": "ha", ReadInputsKey("b"): ReadInputsDigest(compared)}
	if got, ok := ReadCompared(digestOnly, "b"); !ok || !reflect.DeepEqual(got, compared) {
		t.Fatalf("ReadCompared of a digest-only read that found every input = %v, %t; want %v", got, ok, compared)
	}
	for name, joined := range map[string]map[string]string{
		"another read's digest":                        {ReadInputsKey("b"): ReadInputsDigest(map[string]string{"a": "h0"}), ReadComparedKey("b"): ReadComparedValue(compared)},
		"a digest alone whose found inputs are others": {"head:b": "hb", "a": "h0", ReadInputsKey("b"): ReadInputsDigest(compared)},
		"a digest alone that found no input":           {ReadInputsKey("b"): ReadInputsDigest(compared)},
		"no inputs named":                              {ReadInputsKey("b"): ReadInputsDigest(compared), ReadComparedKey("b"): ReadInputsDigest(compared)},
		"no digest":                                    {"head:b": "hb", "a": "ha", ReadComparedKey("b"): ReadComparedValue(compared)},
	} {
		if got, ok := ReadCompared(joined, "b"); ok {
			t.Errorf("ReadCompared beside %s = %v, want none", name, got)
		}
	}
}

func TestDigestOnlyReadRecoversOldComparedInputsBesideGateSnapshot(t *testing.T) {
	t.Parallel()
	compared := map[string]string{"a": "old-a", "attestation:a:tester:1": "old-attestation"}
	joined := map[string]string{
		"a":                                "old-a",
		"attestation:a:tester:1":           "old-attestation",
		HeadReadKey("b"):                   "head-b",
		ReadInputsKey("b"):                 ReadInputsDigest(compared),
		"gate-join:@head":                  "head-b",
		"gate-join:@generation":            "2",
		"gate-join:a":                      "new-a",
		"gate-join:attestation:a:tester:1": "new-attestation",
		"gate-need:attestation:a:tester:1": "new-attestation",
	}
	if got, ok := ReadCompared(joined, "b"); !ok || !reflect.DeepEqual(got, compared) {
		t.Fatalf("ReadCompared with a newer gate snapshot = %v, %t; want %v, true", got, ok, compared)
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
