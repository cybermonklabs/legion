package record

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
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

// An answer of a task's base is recorded only for the head the task passed at and at the epoch the
// read began at, and a carry of the run keeps it with what it is bound to. A later pass discards a
// comparison of the old head; an event that moved the epoch on (SupersedeBaseAncestry) discards a
// comparison begun before it and keeps the answer the record holds; an answer that the base does
// not hold the head clears it, fenced alike.
func TestPassedHeadOnBaseIsFencedAndCarried(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
	held := func(head, tip string, epoch int64) BaseAncestry {
		return BaseAncestry{Head: head, Repo: issue.Repo, Branch: "main", Tip: tip, Epoch: epoch, Held: true}
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		putPlan(t, tx, v, tasks, steps)
		must(t, records.SetPassedHead(ctx, tx, planIssue, gen, "a", "h1"))
		wrote, err := records.RecordBaseAncestry(ctx, tx, planIssue, gen, "a", held("h1", "t1", 0))
		must(t, err)
		if !wrote {
			t.Fatal("the current passed head was not recorded")
		}
		must(t, records.SupersedeBaseAncestry(ctx, tx, planIssue, gen, "a"))
		if wrote, err = records.RecordBaseAncestry(ctx, tx, planIssue, gen, "a", held("h1", "t0", 0)); err != nil || wrote {
			t.Fatalf("an answer read before the push that moved the epoch on wrote %t, %v; want nothing", wrote, err)
		}
		if wrote, err = records.RecordBaseAncestry(ctx, tx, planIssue, gen, "a", BaseAncestry{Head: "h1", Epoch: 0}); err != nil || wrote {
			t.Fatalf("a not-held answer read before the push wrote %t, %v; want nothing", wrote, err)
		}
		if task, _ := readPlan(t, tx, planIssue, gen).TaskOf("a"); task.PassedHeadOnBaseTip != "t1" || task.BaseAncestryEpoch != 1 ||
			!task.HeldOnBase(issue.Repo, "main") || task.HeldOnBase(issue.Repo, "release") {
			t.Fatalf("after the push task = %+v, want the answer of main at t1 kept at epoch 1, of main alone", task)
		}
		if wrote, err = records.RecordBaseAncestry(ctx, tx, planIssue, gen, "a", held("h1", "t2", 1)); err != nil || !wrote {
			t.Fatalf("the read after the push wrote %t, %v; want its commit recorded", wrote, err)
		}
		must(t, records.SetPassedHead(ctx, tx, planIssue, gen, "a", "h2"))
		if wrote, err = records.RecordBaseAncestry(ctx, tx, planIssue, gen, "a", held("h1", "t3", 1)); err != nil || wrote {
			t.Fatalf("a stale comparison of the old head wrote %t, %v; want nothing", wrote, err)
		}
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+1, true))
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+2, false))
		for _, generation := range []uint64{gen, gen + 1} {
			task, ok := readPlan(t, tx, planIssue, generation).TaskOf("a")
			if !ok || task.PassedHead != "h2" || task.PassedHeadOnBase != "h1" || task.PassedHeadOnBaseBranch != "main" ||
				task.PassedHeadOnBaseTip != "t2" || task.BaseAncestryEpoch != 1 || task.HeldOnBase(issue.Repo, "main") {
				t.Fatalf("generation %d task = %+v, want h2 with the earlier h1 answer of main at t2, which counts for h2 nowhere", generation, task)
			}
		}
		task, ok := readPlan(t, tx, planIssue, gen+2).TaskOf("a")
		if !ok || task.PassedHead != "" || task.PassedHeadOnBase != "" || task.PassedHeadOnBaseBranch != "" || task.BaseAncestryEpoch != 0 {
			t.Fatalf("fresh generation task = %+v, want no inherited heads", task)
		}
		must(t, records.SetPassedHead(ctx, tx, planIssue, gen, "a", "h1"))
		if wrote, err = records.RecordBaseAncestry(ctx, tx, planIssue, gen, "a", BaseAncestry{Head: "h1", Epoch: 1}); err != nil || !wrote {
			t.Fatalf("a not-held answer at the task's epoch wrote %t, %v; want its answer cleared", wrote, err)
		}
		if task, _ := readPlan(t, tx, planIssue, gen).TaskOf("a"); task.PassedHeadOnBase != "" || task.PassedHeadOnBaseTip != "" {
			t.Fatalf("after the not-held answer task = %+v, want no answer", task)
		}
	})
}

// A clear of a task's on-main fact (a plan that moves its base, a repository correction) names the
// issue among the fact's writes, so the fact's settle judges the issue again on the fact it lost. A
// clear that finds no fact to clear names nothing (the control).
func TestAClearedBaseAncestryNamesItsIssueForTheSettle(t *testing.T) {
	t.Parallel()
	records := NewStore()
	for _, tc := range []struct {
		name  string
		clear func(ctx context.Context, tx pgx.Tx, generation uint64) error
	}{
		{name: "a task's", clear: func(ctx context.Context, tx pgx.Tx, generation uint64) error {
			return records.ClearTaskBaseAncestry(ctx, tx, planIssue, generation, "a")
		}},
		{name: "the issue's", clear: func(ctx context.Context, tx pgx.Tx, _ uint64) error {
			return records.ClearIssueBaseAncestry(ctx, tx, planIssue)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			issue := issueFixture(planIssue)
			gen := issue.Generation
			v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
			inTx(t, st, func(tx pgx.Tx) {
				must(t, writeIssue(ctx, tx, records, issue))
				putPlan(t, tx, v, tasks, steps)
				must(t, records.SetPassedHead(ctx, tx, planIssue, gen, "a", "h1"))
				if wrote, err := records.RecordBaseAncestry(ctx, tx, planIssue, gen, "a", BaseAncestry{Head: "h1", Repo: issue.Repo, Branch: "main",
					Tip: "t1", Held: true}); err != nil || !wrote {
					t.Fatalf("record the base ancestry of a: %t, %v", wrote, err)
				}
				kept := WithIssueWrites(ctx)
				must(t, tc.clear(kept, tx, gen))
				if got := IssuesWritten(kept); !reflect.DeepEqual(got, []string{planIssue}) {
					t.Fatalf("the clear of a's on-main fact named %v among the writes, want %s", got, planIssue)
				}
				again := WithIssueWrites(ctx)
				must(t, tc.clear(again, tx, gen))
				if got := IssuesWritten(again); got != nil {
					t.Fatalf("a clear with no fact left named %v among the writes, want none", got)
				}
			})
		})
	}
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
