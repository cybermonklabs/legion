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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func TestCheckedCloseSeparatesEarlierOwnDeliveryFromTheReviewOnlyPull(t *testing.T) {
	t.Parallel()
	const inputHead, movedHead, otherHead = "head-a", "moved-c", "head-d"
	for _, tc := range []struct {
		name      string
		ownerHead string
		open      bool
		other     bool
		carry     bool
		staleOwn  bool
		want      []IndependentPassRequirement
	}{
		{name: "earlier own delivery at the same head", ownerHead: inputHead},
		{name: "open input on an uncarried delivery", ownerHead: movedHead, open: true,
			want: []IndependentPassRequirement{{Task: "a", Head: inputHead}}},
		{name: "earlier own delivery and another included input", ownerHead: inputHead, other: true,
			want: []IndependentPassRequirement{{Task: "d", Head: otherHead}}},
		{name: "carried read releases included work", ownerHead: movedHead, open: true, carry: true},
		{name: "own read is still required at the earlier delivered head", ownerHead: inputHead, staleOwn: true,
			want: []IndependentPassRequirement{{Task: "a", Head: inputHead}}},
		{name: "different earlier delivery does not cover the moved owner", ownerHead: movedHead,
			want: []IndependentPassRequirement{{Task: "a", Head: inputHead}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx, records := t.Context(), NewStore()
			issue := issueFixture(planIssue)
			gen, base := issue.Generation, issue.DefaultBranch
			prA := PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 44, Base: base, HeadSHA: inputHead, State: PullRequestOpen}
			if !tc.open {
				prA.State, prA.MergeSHA, prA.MergedAt, prA.MergedAsOwn = PullRequestMerged, "merge-a", planGivenAt, true
			}
			prC := PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 45, Base: base, HeadSHA: tc.ownerHead,
				State: PullRequestMerged, MergeSHA: "merge-c", MergedAt: planGivenAt.Add(time.Second), MergedAsOwn: true}
			issue.Merge = Merge{Repo: prC.Repo, Number: prC.Number, Head: prC.HeadSHA, SHA: prC.MergeSHA, Base: base, MergedAt: prC.MergedAt}
			if tc.carry {
				prC.ForwardRead = &ForwardRead{
					ForwardMergeRead: ForwardMergeRead{Generation: gen, Task: "c", Repo: prC.Repo, Number: prC.Number,
						BaseBranch: base, From: inputHead, Head: prC.HeadSHA, Carry: true},
					Answer: &dispatch.ForwardMergeAnswer{Read: true, Base: base, From: inputHead, To: prC.HeadSHA, ForwardMergeOnly: true},
				}
			}
			v := PlanVersion{Issue: issue.Key, Generation: gen, Version: 1, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
			step := TaskPlace{Kind: PlaceStep, Position: 1}
			tasks := []PlanTask{
				{Issue: issue.Key, Generation: gen, Task: "a", PlanVersion: 1, State: TaskPassed, Place: step},
				{Issue: issue.Key, Generation: gen, Task: "c", PlanVersion: 1, State: TaskDone, Place: TaskPlace{Kind: PlaceMerge}, Needs: []string{"a"}},
			}
			steps := []PlanStep{
				{Issue: issue.Key, Generation: gen, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "writer"},
				{Issue: issue.Key, Generation: gen, Task: "c", Position: 1, Role: "reviewer", Type: plan.TypeReview, Agent: "checker"},
			}
			inputs := map[string]string{"a": inputHead}
			if tc.other {
				tasks[1].Needs = append(tasks[1].Needs, "d")
				tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: gen, Task: "d", PlanVersion: 1, State: TaskPassed, Place: step})
				steps = append(steps, PlanStep{Issue: issue.Key, Generation: gen, Task: "d", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "other-writer"})
				inputs["d"] = otherHead
			}
			inTx(t, st, func(tx pgx.Tx) {
				must(t, writeIssue(ctx, tx, records, issue))
				putPlan(t, tx, v, tasks, steps)
				must(t, records.MarkRunStarted(ctx, tx, issue.Key, gen, issue.Key, planGivenAt, true))
				var err error
				prA.Branch, err = records.AssignTaskBranch(ctx, tx, taskOf(t, tx, issue.Key, gen, "a").ID)
				must(t, err)
				prC.Branch, err = records.AssignTaskBranch(ctx, tx, taskOf(t, tx, issue.Key, gen, "c").ID)
				must(t, err)
				must(t, records.PutPullRequest(ctx, tx, prA))
				must(t, records.PutPullRequest(ctx, tx, prC))
				for task, head := range inputs {
					must(t, records.SetPassedHead(ctx, tx, issue.Key, gen, task, head))
					must(t, records.PutAttestation(ctx, tx, Attestation{Issue: issue.Key, Generation: gen, Task: task,
						Attester: "c", Position: 1, Entry: 1, SourceHead: head, ReadHead: inputHead, Verdict: "pass"}))
				}
				if !tc.staleOwn {
					read := ReadAnswered(map[string]string{HeadReadKey("a"): inputHead}, "a", map[string]string{})
					must(t, records.SetJoinedHeads(ctx, tx, issue.Key, gen, "a", inputHead, read))
				}
				if tc.carry {
					read := ReadAnswered(map[string]string{"a": inputHead, HeadReadKey("c"): inputHead}, "c", inputs)
					must(t, records.SetJoinedHeads(ctx, tx, issue.Key, gen, "c", inputHead, read))
				}
				stored := readPlan(t, tx, issue.Key, gen)
				owner, _ := stored.TaskOf("c")
				pull, err := records.PullRequestRowByNumber(ctx, tx, prC.Repo, prC.Number)
				must(t, err)
				evidence, err := records.Attestations(ctx, tx, issue.Key, gen)
				must(t, err)
				if pull == nil || stored.ReadStandsOnPull(owner, pull, evidence) != tc.carry {
					t.Fatalf("C's native read should stand = %t at %s, got task %+v, pull %+v", tc.carry, tc.ownerHead, owner, pull)
				}
				got, err := IndependentPassesOwedAtDelivery(ctx, tx, records, issue, ghrepo.Renames{})
				must(t, err)
				if !slices.Equal(got, tc.want) {
					t.Errorf("checked-close debt = %v, want %v", got, tc.want)
				}
			})
		})
	}
}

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

func TestAttestationReplayKeepsTheStepThatActuallyReported(t *testing.T) {
	t.Parallel()
	st, records, ctx := migratedStore(t), NewStore(), t.Context()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	place := TaskPlace{Kind: PlaceStep, Position: 1}
	keepPlan := func(tx pgx.Tx, version int, role, typ string) {
		t.Helper()
		v, tasks, steps := ownersPlan(planIssue, gen, version, planOwner, planGivenAt)
		c := PlanTask{Issue: planIssue, Generation: gen, Task: "c", PlanVersion: version,
			Needs: []string{"a"}, State: TaskRunning, Place: place}
		if version > 1 {
			tasks[0].BlockID, c.BlockID = planIssue+"/plan-md#a@1", planIssue+"/plan-md#c@1"
		}
		tasks = append(tasks, c)
		steps = append(steps, PlanStep{Issue: planIssue, Generation: gen, Task: "c", Position: 1, Role: role, Type: plan.Type(typ)})
		putPlan(t, tx, v, tasks, steps)
	}
	startRole := func(tx pgx.Tx, task TaskID, role, id string) Run {
		t.Helper()
		run, err := records.StartRun(ctx, tx, task, place, RunStart{
			Claim: claim.Token("legion-legion-legion-208-" + role), StartedAt: planGivenAt,
			Entry: RunEntry{Entry: 8}, Record: func(StepRef) StepRecord { return StepRecord{ID: id, Role: role} },
		})
		must(t, err)
		return run
	}
	const oldStep, newStep = "16aee37d-b058-49b3-98a4-164ed7e6467a", "b2f976d1-52fa-4b01-ac1f-159d42029802"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		keepPlan(tx, 1, "tester", "testing")
		task := taskOf(t, tx, planIssue, gen, "c").ID
		before := startRole(tx, task, "tester", oldStep)
		evidence := Attestation{Issue: planIssue, Generation: gen, Task: "a",
			Attester: "c", Position: 1, Entry: 8, Attempt: 1, SourceHead: "source", ReadHead: "joined", Verdict: "pass"}
		must(t, records.PutAttestation(ctx, tx, evidence))
		var first string
		must(t, tx.QueryRow(ctx, `select payload->>'step' from outbox where kind = $1`, string(OutboxKindAttestationRecord)).Scan(&first))
		if first != oldStep {
			t.Fatalf("the tester published step %q, want %q before the plan edit", first, oldStep)
		}
		_, err := tx.Exec(ctx, `delete from outbox where kind = $1`, string(OutboxKindAttestationRecord))
		must(t, err)
		end(t, tx, before.Ref)
		must(t, records.StopTask(ctx, tx, task, "replace the tester"))
		keepPlan(tx, 2, "reviewer", "review")
		var upgraded string
		must(t, tx.QueryRow(ctx, `delete from outbox where kind = $1 and payload->>'attester_block_id' = $2
			returning payload->>'step'`, string(OutboxKindAttestationRecord), planIssue+"/plan-md#c@1").Scan(&upgraded))
		if upgraded != oldStep {
			t.Fatalf("identifying the legacy task changed the tester's step from %q to %q", oldStep, upgraded)
		}
		after := startRole(tx, taskOf(t, tx, planIssue, gen, "c").ID, "reviewer", newStep)
		if before.Entry != after.Entry || before.Ref.Position() != after.Ref.Position() || before.Kept.ID == after.Kept.ID || before.Role == after.Role {
			t.Fatalf("did not create a role-local entry collision: before %+v, after %+v", before, after)
		}
		for _, replay := range []struct {
			name  string
			queue func()
		}{
			{"boot", func() { _, err := records.QueueOpenAttestations(ctx, tx, issue.Project); must(t, err) }},
			{"carry", func() { must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+1, true)) }},
		} {
			replay.queue()
			var step, targetBlock, attesterBlock string
			must(t, tx.QueryRow(ctx, `select payload->>'step', payload->>'task_block_id', payload->>'attester_block_id'
				from outbox where kind = $1`, string(OutboxKindAttestationRecord)).Scan(&step, &targetBlock, &attesterBlock))
			if step != oldStep || targetBlock != planIssue+"/plan-md#a@1" || attesterBlock != planIssue+"/plan-md#c@1" {
				t.Errorf("%s sent %q for (%q, %q), want the tester's step for the unchanged task identities", replay.name, step, targetBlock, attesterBlock)
			}
			_, err := tx.Exec(ctx, `delete from outbox where kind = $1`, string(OutboxKindAttestationRecord))
			must(t, err)
		}
		evidence.Verdict, evidence.Attempt = "read", 2
		must(t, records.PutAttestation(ctx, tx, evidence))
		current, err := records.Attestations(ctx, tx, planIssue, gen)
		must(t, err)
		if len(current) != 1 || current[0].Verdict != "read" || current[0].Step != newStep {
			t.Fatalf("the reviewer reported its verdict and got %+v, want read with the reviewer's own step %q", current, newStep)
		}
	})
}

func TestACarriedRunsVerdictNamesItsStepRecord(t *testing.T) {
	t.Parallel()
	st, records, ctx := migratedStore(t), NewStore(), t.Context()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	place := TaskPlace{Kind: PlaceStep, Position: 1}
	v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
	tasks = append(tasks, PlanTask{Issue: planIssue, Generation: gen, Task: "c", PlanVersion: 1, Needs: []string{"a"}, State: TaskRunning, Place: place})
	steps = append(steps, PlanStep{Issue: planIssue, Generation: gen, Task: "c", Position: 1, Role: "tester", Type: "testing"})
	const step = "7d0c6a52-3a8e-4f5b-9c61-2e4b8f0d1a93"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		putPlan(t, tx, v, tasks, steps)
		run, err := records.StartRun(ctx, tx, taskOf(t, tx, planIssue, gen, "c").ID, place, RunStart{
			Claim: claim.Token("legion-legion-legion-208-tester"), StartedAt: planGivenAt,
			Entry: RunEntry{Entry: 8}, Record: func(StepRef) StepRecord { return StepRecord{ID: step, Role: "tester"} },
		})
		must(t, err)
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+1, true))
		must(t, records.PutAttestation(ctx, tx, Attestation{Issue: planIssue, Generation: gen + 1, Task: "a", Attester: "c", Position: 1,
			Entry: run.Entry.Entry, Attempt: 1, SourceHead: "source", ReadHead: "joined", Verdict: "pass", Step: run.Kept.ID}))
		current, err := records.Attestations(ctx, tx, planIssue, gen+1)
		must(t, err)
		var queued string
		must(t, tx.QueryRow(ctx, `select payload->>'step' from outbox where kind = $1 and (payload->>'generation')::bigint = $2`,
			string(OutboxKindAttestationRecord), int64(gen+1)).Scan(&queued))
		if len(current) != 1 || current[0].Step != step || queued != step {
			t.Fatalf("the carried run's verdict = %+v, queued step %q; want both to name the run's step record %s", current, queued, step)
		}
	})
}

func TestTheBootQueuesTheAttestationsOfOpenRuns(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	open, done, other := issueFixture(planIssue), issueFixture("LEGION-301"), issueFixture("OTHER-9")
	other.Project = "OTHER"
	const step = "0b5e5a3e-8a43-4d2c-9a4e-3f1d1d2a7b10"
	unqueued := func(issue Issue, generation uint64) Attestation {
		return Attestation{Issue: issue.Key, Generation: generation, Task: "a", Attester: "c", Position: 1, Entry: 2, Attempt: 1,
			SourceHead: "implementation-a", ReadHead: "joined-a", Verdict: "pass", Step: step}
	}
	stepless := unqueued(open, open.Generation)
	stepless.Position, stepless.Step = 2, ""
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
		for _, a := range []Attestation{unqueued(open, open.Generation), unqueued(open, open.Generation-1), unqueued(done, done.Generation),
			unqueued(other, other.Generation), stepless} {
			_, err := tx.Exec(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report, step_id)
				values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'',$11)`, a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Step)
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
