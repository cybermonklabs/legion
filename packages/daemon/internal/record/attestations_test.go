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
		SourceHead: "implementation-a", ReadHead: "joined-a", Verdict: "pass", Report: "test-report", Step: "16aee37d-b058-49b3-98a4-164ed7e6467a"}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		putPlan(t, tx, v, tasks, steps)
		_, err := records.StartRun(ctx, tx, taskOf(t, tx, planIssue, gen, "c").ID, TaskPlace{Kind: PlaceStep, Position: 1}, RunStart{
			Claim: claim.Token("legion-legion-legion-208-tester"), StartedAt: planGivenAt, Entry: RunEntry{Entry: a.Entry},
			Record: func(StepRef) StepRecord { return StepRecord{ID: a.Step, Role: "tester"} },
		})
		must(t, err)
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
	startRole := func(tx pgx.Tx, task TaskID, role, id, head string) Run {
		t.Helper()
		run, err := records.StartRun(ctx, tx, task, place, RunStart{
			Claim: claim.Token("legion-legion-legion-208-" + role), StartedAt: planGivenAt,
			Entry: RunEntry{Entry: 8}, Record: func(StepRef) StepRecord { return StepRecord{ID: id, Role: role} },
			AttestationPulls: []AttestationPull{{Repo: "acme/widgets", Number: 42, Head: head}},
		})
		must(t, err)
		return run
	}
	const oldStep, newStep = "16aee37d-b058-49b3-98a4-164ed7e6467a", "b2f976d1-52fa-4b01-ac1f-159d42029802"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		keepPlan(tx, 1, "tester", "testing")
		task := taskOf(t, tx, planIssue, gen, "c").ID
		before := startRole(tx, task, "tester", oldStep, "tester-launch-head")
		evidence := Attestation{Issue: planIssue, Generation: gen, Task: "a",
			Attester: "c", Position: 1, Entry: 8, Attempt: 1, Step: oldStep, SourceHead: "source", ReadHead: "joined", Verdict: "pass"}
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
		after := startRole(tx, taskOf(t, tx, planIssue, gen, "c").ID, "reviewer", newStep, "reviewer-launch-head")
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
			var step, targetBlock, attesterBlock, repo, head string
			var number int
			must(t, tx.QueryRow(ctx, `select payload->>'step', payload->>'task_block_id', payload->>'attester_block_id',
				payload->>'repo', (payload->>'pull_request')::int, payload->>'read_head' from outbox where kind = $1`,
				string(OutboxKindAttestationRecord)).Scan(&step, &targetBlock, &attesterBlock, &repo, &number, &head))
			if step != oldStep || targetBlock != planIssue+"/plan-md#a@1" || attesterBlock != planIssue+"/plan-md#c@1" ||
				repo != "acme/widgets" || number != 42 || head != "tester-launch-head" {
				t.Errorf("%s sent step %q for (%q, %q) at %s#%d head %q; want the original tester's step and launch head",
					replay.name, step, targetBlock, attesterBlock, repo, number, head)
			}
			_, err := tx.Exec(ctx, `delete from outbox where kind = $1`, string(OutboxKindAttestationRecord))
			must(t, err)
		}
		evidence.Verdict, evidence.Attempt, evidence.Step = "read", 2, newStep
		must(t, records.PutAttestation(ctx, tx, evidence))
		current, err := records.Attestations(ctx, tx, planIssue, gen)
		must(t, err)
		if len(current) != 1 || current[0].Verdict != "read" || current[0].Step != newStep {
			t.Fatalf("the reviewer reported its verdict and got %+v, want read with the reviewer's own step %q", current, newStep)
		}
	})
}

func TestAnIntegrationAttestationNamesTheInputPullRequestAtItsPassedHead(t *testing.T) {
	t.Parallel()
	st, records, ctx := migratedStore(t), NewStore(), t.Context()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	const (
		implementationID = "16aee37d-b058-49b3-98a4-164ed7e6467a"
		attestationID    = "b2f976d1-52fa-4b01-ac1f-159d42029802"
	)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
		place := TaskPlace{Kind: PlaceStep, Position: 1}
		tasks = append(tasks, PlanTask{Issue: planIssue, Generation: gen, Task: "c", PlanVersion: 1,
			Needs: []string{"a"}, State: TaskRunning, Place: place})
		steps = append(steps, PlanStep{Issue: planIssue, Generation: gen, Task: "c", Position: 1, Role: "tester", Type: plan.TypeTesting})
		putPlan(t, tx, v, tasks, steps)
		input := PullRequest{Repo: "acme/widgets", Number: 41, HeadSHA: "later-a"}
		implemented, err := records.StartRun(ctx, tx, taskOf(t, tx, planIssue, gen, "a").ID, place, RunStart{
			Claim: claim.Token("legion-legion-legion-208-implementer"), StartedAt: planGivenAt, Entry: RunEntry{Entry: 1},
			Record: func(StepRef) StepRecord {
				return StepRecord{ID: implementationID, Role: planStepOne, Type: string(plan.TypeImplementation)}
			},
			PullRequestRead: true, PullRequest: &input,
		})
		must(t, err)
		_, ended, err := records.EndRun(ctx, tx, implemented.Ref, "passed-a")
		must(t, err)
		if !ended {
			t.Fatal("the implementation run did not end")
		}
		must(t, records.SetPassedHead(ctx, tx, planIssue, gen, "a", "passed-a"))
		integration := PullRequest{Repo: "acme/widgets", Number: 42, HeadSHA: "joined-c"}
		_, err = records.StartRun(ctx, tx, taskOf(t, tx, planIssue, gen, "c").ID, place, RunStart{
			Claim: claim.Token("legion-legion-legion-208-tester"), StartedAt: planGivenAt, Entry: RunEntry{Entry: 2},
			Record:          func(StepRef) StepRecord { return StepRecord{ID: attestationID, Role: "tester"} },
			PullRequestRead: true, PullRequest: &integration,
			AttestationPulls: []AttestationPull{{Repo: integration.Repo, Number: integration.Number, Head: integration.HeadSHA}},
		})
		must(t, err)
		a := Attestation{Issue: planIssue, Generation: gen, Task: "a", Attester: "c", Position: 1, Entry: 2,
			Step: attestationID, SourceHead: "passed-a", ReadHead: "proved-c", Verdict: "pass"}
		must(t, records.PutAttestation(ctx, tx, a))
		var head string
		err = tx.QueryRow(ctx, `select payload->>'read_head' from outbox where kind = $1 and issue = $2
			and payload->>'repo' = $3 and (payload->>'pull_request')::int = $4`,
			string(OutboxKindAttestationRecord), planIssue, input.Repo, input.Number).Scan(&head)
		if err != nil || head != a.SourceHead {
			t.Errorf("integration attestation for %s#%d read head %q (%v), want the input's passed head %q",
				input.Repo, input.Number, head, err, a.SourceHead)
		}
		err = tx.QueryRow(ctx, `select payload->>'read_head' from outbox where kind = $1 and issue = $2
			and payload->>'repo' = $3 and (payload->>'pull_request')::int = $4`,
			string(OutboxKindAttestationRecord), planIssue, integration.Repo, integration.Number).Scan(&head)
		if err != nil || head != a.ReadHead {
			t.Fatalf("integration attestation for its own pull request read head %q (%v), want the later verified read head %q",
				head, err, a.ReadHead)
		}
	})
}

func TestAnAttestationWithAnEmptyLaunchSnapshotQueuesAnUnscopedVerdict(t *testing.T) {
	t.Parallel()
	st, records, ctx := migratedStore(t), NewStore(), t.Context()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	const stepID = "16aee37d-b058-49b3-98a4-164ed7e6467a"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
		place := TaskPlace{Kind: PlaceStep, Position: 1}
		tasks = append(tasks, PlanTask{Issue: planIssue, Generation: gen, Task: "c", PlanVersion: 1,
			Needs: []string{"a"}, State: TaskRunning, Place: place})
		steps = append(steps, PlanStep{Issue: planIssue, Generation: gen, Task: "c", Position: 1, Role: "tester", Type: plan.TypeTesting})
		putPlan(t, tx, v, tasks, steps)
		run, err := records.StartRun(ctx, tx, taskOf(t, tx, planIssue, gen, "c").ID, place, RunStart{
			Claim: claim.Token("legion-legion-legion-208-tester"), StartedAt: planGivenAt, Entry: RunEntry{Entry: 2},
			Record:           func(StepRef) StepRecord { return StepRecord{ID: stepID, Role: "tester"} },
			PullRequestRead:  true,
			AttestationPulls: []AttestationPull{},
		})
		must(t, err)
		if run.PullRequest != nil || run.AttestationPulls == nil || len(run.AttestationPulls) != 0 {
			t.Fatalf("run named a pull request or lacked an explicit empty snapshot: %+v", run)
		}
		a := Attestation{Issue: planIssue, Generation: gen, Task: "a", Attester: "c", Position: 1, Entry: 2, Attempt: 1,
			Step: stepID, SourceHead: "implementation-a", ReadHead: "joined-a", Verdict: "pass"}
		must(t, records.PutAttestation(ctx, tx, a))

		assertUnscoped := func(source string, generation uint64) {
			t.Helper()
			rows, err := tx.Query(ctx, `delete from outbox where issue = $1 and kind = $2 returning payload`,
				planIssue, string(OutboxKindAttestationRecord))
			must(t, err)
			got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (AttestationRecord, error) {
				var payload []byte
				var queued AttestationRecord
				if err := row.Scan(&payload); err != nil {
					return queued, err
				}
				err := json.Unmarshal(payload, &queued)
				return queued, err
			})
			must(t, err)
			want := []AttestationRecord{{Generation: generation, Task: "a", Attester: "c", Place: 1, Entry: 2, Attempt: 1,
				Step: stepID, SourceHead: "implementation-a", ReadHead: "joined-a", Verdict: "pass"}}
			if !slices.Equal(got, want) {
				t.Errorf("%s queued %+v, want one verdict with no named pull request: %+v", source, got, want)
			}
		}
		assertUnscoped("completion", gen)
		replayed, err := records.QueueOpenAttestations(ctx, tx, issue.Project)
		must(t, err)
		if replayed != 1 {
			t.Errorf("boot queued %d rows, want one", replayed)
		}
		assertUnscoped("boot", gen)
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+1, true))
		assertUnscoped("carry", gen+1)
	})
}

func TestAnAttestationPassDoesNotCreditPullRequestsTheCurrentRunDidNotRead(t *testing.T) {
	t.Parallel()
	x := AttestationPull{Repo: "acme/widgets", Number: 41, Head: "read-x"}
	y := AttestationPull{Repo: "acme/widgets", Number: 42, Head: "read-y"}
	withAttestationPublications(t, func(f *attestationPublicationFixture) {
		f.report("fail", x)
		first := f.checkQueued("first failure", "fail", x)

		f.report("pass", y)
		current := f.checkQueued("later pass", "pass", y)
		var head string
		var carried bool
		err := f.tx.QueryRow(t.Context(), `select pull.head, coalesce(pull.carried, false)
			from task_attestations a
			cross join lateral jsonb_to_recordset(a.publication_pulls) as pull(repo text, pull_request int, head text, carried bool)
			where a.issue = $1 and a.generation = $2 and a.task = 'a' and a.attester = 'c' and a.position = 1
				and pull.repo = $3 and pull.pull_request = $4`,
			f.issue.Key, int64(f.issue.Generation), x.Repo, x.Number).Scan(&head, &carried)
		if err != nil || head != x.Head || !carried {
			t.Errorf("after the pass, %s#%d has saved head %q, carried %t (%v); want carried at %q",
				x.Repo, x.Number, head, carried, err, x.Head)
		}

		replayed, err := f.records.QueueOpenAttestations(t.Context(), f.tx, f.issue.Project)
		must(t, err)
		if replayed != 2 {
			t.Errorf("boot queued %d rows, want two", replayed)
		}
		if got := f.takeQueued(); !slices.Equal(got, append(first, current...)) {
			t.Errorf("boot replay = %+v, want the old failure followed by the current pass", got)
		}

		f.report("fail", y)
		f.checkQueued("failure after the pass", "fail", x, y)
	})
}

// A read is a reviewer's completed read of the pull requests its run read, so it names only those,
// as the round's pass after it does: a pull request an earlier verdict named and this run did not
// read keeps its earlier pass until a fail revokes it.
func TestAnAttestationReadNamesOnlyThePullRequestsItsRunRead(t *testing.T) {
	t.Parallel()
	x := AttestationPull{Repo: "acme/widgets", Number: 41, Head: "read-x"}
	y := AttestationPull{Repo: "acme/widgets", Number: 42, Head: "passed-y"}
	withAttestationPublications(t, func(f *attestationPublicationFixture) {
		f.report("pass", x, y)
		f.checkQueued("first pass", "pass", x, y)

		y.Head = "read-y"
		f.report("read", y)
		f.checkQueued("later read", "read", y)
		f.report("pass", y)
		f.checkQueued("the round's pass after the read", "pass", y)

		f.report("fail", y)
		f.checkQueued("failure after the pass", "fail", x, y)
	})
}

func TestAttestationReplayKeepsTheLastRecordOfEachPullRequest(t *testing.T) {
	t.Parallel()
	for _, replay := range []string{"carry", "bind", "boot with a sibling pending"} {
		t.Run(replay, func(t *testing.T) {
			t.Parallel()
			withAttestationPublications(t, func(f *attestationPublicationFixture) {
				ctx, key, gen := t.Context(), f.issue.Key, f.issue.Generation
				x := AttestationPull{Repo: "acme/widgets", Number: 41, Head: "read-x"}
				y := AttestationPull{Repo: "acme/widgets", Number: 42, Head: "read-y"}
				f.report("pass", x)
				first := f.checkQueued("the delivered pass for X", "pass", x)
				f.report("read", y)
				second := f.checkQueued("the later read of Y only", "read", y)
				if len(first) != 1 || len(second) != 1 {
					t.Fatalf("the two original publications were %+v and %+v, want one each", first, second)
				}
				want := []AttestationRecord{first[0], second[0]}
				switch replay {
				case "carry":
					must(t, f.records.CarryPlan(ctx, f.tx, key, gen, gen+1, true))
					for i := range want {
						want[i].Generation++
					}
				case "bind":
					target, attester := key+"/plan-md#a@1", key+"/plan-md#c@1"
					tag, err := f.tx.Exec(ctx, `update plan_tasks set block_id = case task when 'a' then $3 else $4 end
						where issue = $1 and generation = $2 and task in ('a', 'c')`, key, int64(gen), target, attester)
					must(t, err)
					if tag.RowsAffected() != 2 {
						t.Fatalf("assigned %d block IDs, want two", tag.RowsAffected())
					}
					must(t, f.records.bindLegacyAttestationBlocks(ctx, f.tx, key, gen))
					for i := range want {
						want[i].TaskBlockID, want[i].AttesterBlockID = target, attester
					}
				case "boot with a sibling pending":
					row, err := NewOutboxRow(key, second[0], planGivenAt)
					must(t, err)
					must(t, f.records.Enqueue(ctx, f.tx, row))
					n, err := f.records.QueueOpenAttestations(ctx, f.tx, f.issue.Project)
					must(t, err)
					if n != 1 {
						t.Errorf("boot queued %d writes, want only X's missing pass", n)
					}
				}
				if got := f.takeQueued(); !slices.Equal(got, want) {
					t.Errorf("%s queued %+v, want the last record for each pull under its new key: %+v", replay, got, want)
				}
				if replay != "boot with a sibling pending" {
					var saved []attestationPublicationEntry
					must(t, f.tx.QueryRow(ctx, `select publication_pulls from task_attestations
						where issue = $1 and generation = $2 and task = 'a' and attester = 'c' and position = 1`,
						key, int64(want[0].Generation)).Scan(&saved))
					if len(saved) != len(want) {
						t.Fatalf("%s saved %+v, want two publications", replay, saved)
					}
					for _, record := range want {
						i := slices.IndexFunc(saved, func(p attestationPublicationEntry) bool { return p.Number == record.PullRequest })
						if i < 0 {
							t.Errorf("%s saved no publication for pull request %d", replay, record.PullRequest)
							continue
						}
						p := saved[i].LastPublication
						if p.Generation != record.Generation || p.TaskBlockID != record.TaskBlockID || p.AttesterBlockID != record.AttesterBlockID ||
							p.Step != record.Step || p.Verdict != record.Verdict || p.ReadHead != record.ReadHead {
							t.Errorf("%s saved %+v for pull request %d, want the re-keyed record %+v", replay, p, record.PullRequest, record)
						}
					}
				}
			})
		})
	}
}

func TestALegacyUnscopedAttestationCanBeRevokedAfterUpgrade(t *testing.T) {
	t.Parallel()
	for _, replay := range []string{"new verdict", "boot", "carry"} {
		t.Run(replay, func(t *testing.T) {
			t.Parallel()
			const legacyHead = "legacy-read"
			pull := AttestationPull{Repo: "acme/widgets", Number: 42, Head: "launch-head"}
			withAttestationPublications(t, func(f *attestationPublicationFixture) {
				ctx := t.Context()
				f.reportAt("pass", legacyHead, pull)
				f.checkQueued("the fixture's initial verdict", "pass", pull)
				// The earlier writer saved the verdict but published it with neither pull request field.
				_, err := f.tx.Exec(ctx, `update task_attestations set publication_pulls = null where issue = $1`, f.issue.Key)
				must(t, err)
				a, err := f.records.Attestations(ctx, f.tx, f.issue.Key, f.issue.Generation)
				must(t, err)
				if len(a) != 1 {
					t.Fatalf("legacy verdict = %+v, want one", a)
				}
				row, err := NewOutboxRow(f.issue.Key, AttestationRecord{
					Generation: a[0].Generation, Task: a[0].Task, Attester: a[0].Attester, Place: a[0].Position,
					Step: a[0].Step, Entry: a[0].Entry, SourceHead: a[0].SourceHead, ReadHead: a[0].ReadHead, Verdict: "pass",
				}, planGivenAt)
				must(t, err)
				must(t, f.records.Enqueue(ctx, f.tx, row))
				f.checkQueued("the earlier daemon's delivered pass", "pass", AttestationPull{Head: legacyHead})
				switch replay {
				case "boot":
					_, err := f.records.QueueOpenAttestations(ctx, f.tx, f.issue.Project)
					must(t, err)
					f.checkQueued("boot's replay of the old pass", "pass", pull)
				case "carry":
					gen := f.issue.Generation
					must(t, f.records.CarryPlan(ctx, f.tx, f.issue.Key, gen, gen+1, true))
					f.issue.Generation++
					f.checkQueued("carry's replay of the old pass", "pass", pull)
					must(t, writeIssue(ctx, f.tx, f.records, f.issue))
					f.attester = taskOf(t, f.tx, f.issue.Key, f.issue.Generation, "c").ID
				}
				f.reportAt("fail", "new-read", pull)
				f.checkQueued("the new failure", "fail", pull, AttestationPull{Head: legacyHead})
			})
		})
	}
}

func TestAnIntegrationAttestationNamesTheCurrentInputPullAtItsVerifiedHead(t *testing.T) {
	t.Parallel()
	withAttestationPublications(t, func(f *attestationPublicationFixture) {
		ctx := t.Context()
		a := taskOf(t, f.tx, f.issue.Key, f.issue.Generation, "a").ID
		branch, err := f.records.AssignTaskBranch(ctx, f.tx, a)
		must(t, err)
		input := AttestationPull{Repo: strings.ToLower(f.issue.GitHubRepo), Number: 41, Head: "source-a"}
		must(t, f.records.PutPullRequest(ctx, f.tx, PullRequest{Issue: f.issue.Key, Repo: f.issue.GitHubRepo, Number: input.Number,
			Branch: branch, HeadSHA: input.Head, Base: f.issue.DefaultBranch, State: PullRequestOpen}))
		must(t, f.records.SetPassedHead(ctx, f.tx, f.issue.Key, f.issue.Generation, "a", input.Head))
		// The core can take a passed head from the task's pull request without an implementation
		// run ending at that commit. Its current pull request identifies the verified source head.
		joined := AttestationPull{Repo: input.Repo, Number: 42, Head: "joined-c"}
		f.report("pass", joined)
		f.checkQueued("the integration pass", "pass", input, joined)
	})
}

func TestAttestationPullNamesFollowARepositoryRenameOrPullRequestMove(t *testing.T) {
	t.Parallel()
	for _, all := range []bool{true, false} {
		t.Run(fmt.Sprintf("repository rename=%t", all), func(t *testing.T) {
			t.Parallel()
			const from, to = "acme/widgets", "Acme/Renamed"
			x := AttestationPull{Repo: from, Number: 41, Head: "read-x"}
			y := AttestationPull{Repo: from, Number: 42, Head: "read-y"}
			withAttestationPublications(t, func(f *attestationPublicationFixture) {
				ctx := t.Context()
				for _, pull := range []AttestationPull{x, y} {
					must(t, f.records.PutPullRequest(ctx, f.tx, PullRequest{Issue: f.issue.Key, Repo: from,
						Number: pull.Number, HeadSHA: pull.Head, State: PullRequestOpen, Branch: fmt.Sprintf("fix/pr-%d", pull.Number)}))
				}
				f.report("pass", x, y)
				_, err := f.tx.Exec(ctx, `update step_starts set given_pull_known = true, given_pull_repo = $2, given_pull_number = 41
					where issue = $1 and task = 'c'`, f.issue.Key, "Acme/Widgets")
				must(t, err)
				if all {
					_, err = RenameIssueRepository(ctx, f.tx, f.issue.Key, from, to)
				} else {
					err = f.records.MovePullRequest(ctx, f.tx, from, x.Number, to)
				}
				must(t, err)
				x.Repo = strings.ToLower(to)
				if all {
					y.Repo = x.Repo
				}
				run, found, err := f.records.LatestRun(ctx, f.tx, f.issue.Key, TaskPlace{Kind: PlaceStep, Position: 1}.StepPlace("c"))
				must(t, err)
				if !found || run.Entry.GivenPull.Repo != to || run.Entry.GivenPull.Number != x.Number ||
					!slices.Equal(run.AttestationPulls, []AttestationPull{x, y}) {
					t.Errorf("the renamed run (found %t) keeps given pull %+v and snapshot %+v, want %s#%d and %+v",
						found, run.Entry.GivenPull, run.AttestationPulls, to, x.Number, []AttestationPull{x, y})
				}
				f.checkQueued("pending writes after rename", "pass", x, y)
				_, err = f.records.QueueOpenAttestations(ctx, f.tx, f.issue.Project)
				must(t, err)
				f.checkQueued("boot after rename", "pass", x, y)
			})
		})
	}
}

func TestRenamingAPullRepublishesDeliveredAttestationsWithoutABoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verdict string
		move          bool
	}{
		{name: "rename after pass", verdict: "pass"},
		{name: "rename after read", verdict: "read"},
		{name: "rename after fail", verdict: "fail"},
		{name: "move after fail", verdict: "fail", move: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const from, to = "acme/widgets", "Acme/Renamed"
			x := AttestationPull{Repo: from, Number: 41, Head: "read-x"}
			carried := AttestationPull{Repo: from, Number: 42, Head: "previous-read"}
			unchanged := AttestationPull{Repo: strings.ToLower(to), Number: 43, Head: "read-y"}
			withAttestationPublications(t, func(f *attestationPublicationFixture) {
				ctx := t.Context()
				for _, pull := range []AttestationPull{x, carried, unchanged} {
					must(t, f.records.PutPullRequest(ctx, f.tx, PullRequest{Issue: f.issue.Key, Repo: pull.Repo,
						Number: pull.Number, HeadSHA: pull.Head, State: PullRequestOpen, Branch: fmt.Sprintf("fix/pr-%d", pull.Number)}))
				}
				f.report("pass", carried)
				previous := f.checkQueued("delivery of the previous pass", "pass", carried)
				f.report(tc.verdict, x, unchanged)
				sent := []AttestationPull{unchanged, x}
				if tc.verdict == "fail" {
					sent = append(sent, carried)
				}
				current := f.checkQueued("delivery before the rename", tc.verdict, sent...)

				if tc.move {
					must(t, f.records.MovePullRequest(ctx, f.tx, from, x.Number, to))
				} else {
					written, err := RenameIssueRepository(ctx, f.tx, f.issue.Key, from, to)
					must(t, err)
					if rewritten := written.Rows[RenameTableOutbox]; rewritten != 0 {
						t.Errorf("rename rewrote %d outbox rows, want none because delivery drained them", rewritten)
					}
					if queued := written.AttestationsQueued; queued != 2 {
						t.Errorf("rename queued %d new attestation rows, want both renamed pulls", queued)
					}
				}
				var want []AttestationRecord
				for _, write := range current {
					if write.Repo == from && (!tc.move || write.PullRequest == x.Number) {
						write.Repo = strings.ToLower(to)
						want = append(want, write)
					}
				}
				if tc.verdict != "fail" && !tc.move {
					for _, write := range previous {
						write.Repo = strings.ToLower(to)
						want = append(want, write)
					}
				}
				if got := f.takeQueued(); !slices.Equal(got, want) {
					t.Errorf("rename queued %+v, want the last delivered record of each renamed pull: %+v", got, want)
				}
			})
		})
	}
}

func TestRenameRepublishesADeliveredPullWhileItsSiblingWriteIsPending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		sameRepo, singleMove bool
	}{
		{name: "repository rename with same number in another repository"},
		{name: "repository rename with another pull still pending", sameRepo: true},
		{name: "single pull request move", sameRepo: true, singleMove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const from, to = "acme/widgets", "Acme/Renamed"
			delivered := AttestationPull{Repo: from, Number: 41, Head: "read-x"}
			pending := AttestationPull{Repo: "acme/zone", Number: 41, Head: "read-y"}
			if tc.sameRepo {
				pending.Repo, pending.Number = from, 42
			}
			withAttestationPublications(t, func(f *attestationPublicationFixture) {
				ctx := t.Context()
				for _, pull := range []AttestationPull{delivered, pending} {
					must(t, f.records.PutPullRequest(ctx, f.tx, PullRequest{Issue: f.issue.Key, Repo: pull.Repo,
						Number: pull.Number, HeadSHA: pull.Head, State: PullRequestOpen, Branch: "fix/" + pull.Head}))
				}
				f.report("pass", delivered, pending)
				sent, err := f.tx.Exec(ctx, `delete from outbox where issue = $1 and kind = $2
					and payload->>'repo' = $3 and (payload->>'pull_request')::int = $4`,
					f.issue.Key, string(OutboxKindAttestationRecord), delivered.Repo, delivered.Number)
				must(t, err)
				if sent.RowsAffected() != 1 {
					t.Fatalf("delivered %d writes, want precisely the first pull request's write", sent.RowsAffected())
				}
				if tc.singleMove {
					must(t, f.records.MovePullRequest(ctx, f.tx, from, delivered.Number, to))
				} else {
					_, err := RenameIssueRepository(ctx, f.tx, f.issue.Key, from, to)
					must(t, err)
				}
				delivered.Repo = strings.ToLower(to)
				if tc.sameRepo && !tc.singleMove {
					pending.Repo = delivered.Repo
				}
				f.checkQueued("rename after partial delivery", "pass", delivered, pending)
			})
		})
	}
}

func TestRenameKeepsAnAttestationAfterItsOldLeaseFinishes(t *testing.T) {
	t.Parallel()
	const from, to = "acme/widgets", "Acme/Renamed"
	for _, tc := range []string{"repository rename", "pull request move"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			ctx, st := t.Context(), migratedStore(t)
			var f *attestationPublicationFixture
			inTx(t, st, func(tx pgx.Tx) {
				f = newAttestationPublicationFixture(t, tx)
				pull := AttestationPull{Repo: from, Number: 41, Head: "read-x"}
				must(t, f.records.PutPullRequest(ctx, tx, PullRequest{Issue: f.issue.Key, Repo: from,
					Number: pull.Number, HeadSHA: pull.Head, State: PullRequestOpen, Branch: "fix/x"}))
				f.report("pass", pull)
			})

			claim := func(tx pgx.Tx) OutboxRow {
				t.Helper()
				var now time.Time
				must(t, tx.QueryRow(ctx, `select now()`).Scan(&now))
				rows, err := f.records.DueRows(ctx, tx, f.issue.Project, f.issue.Key, []OutboxKind{OutboxKindAttestationRecord}, now)
				must(t, err)
				if len(rows) != 1 {
					t.Fatalf("found %d due attestation rows, want exactly one", len(rows))
				}
				row, claimed, err := f.records.ClaimRow(ctx, tx, rows[0].ID, now, time.Minute)
				must(t, err)
				if !claimed {
					t.Fatalf("could not claim due attestation row %d", rows[0].ID)
				}
				return row
			}
			var old OutboxRow
			inTx(t, st, func(tx pgx.Tx) { old = claim(tx) })
			payload, err := DecodeOutboxPayload(old)
			must(t, err)
			want := payload.(AttestationRecord)
			if want.Repo != from || want.PullRequest != 41 || want.ReadHead != "read-x" {
				t.Fatalf("the claim captured %+v, want the old name and head", want)
			}

			inTx(t, st, func(tx pgx.Tx) {
				if tc == "pull request move" {
					must(t, f.records.MovePullRequest(ctx, tx, from, want.PullRequest, to))
				} else {
					_, err := RenameIssueRepository(ctx, tx, f.issue.Key, from, to)
					must(t, err)
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				must(t, f.records.FinishLeasedOutbox(ctx, tx, old.ID, old.LeaseToken))
			})
			inTx(t, st, func(tx pgx.Tx) {
				next := claim(tx)
				payload, err := DecodeOutboxPayload(next)
				must(t, err)
				want.Repo = strings.ToLower(to)
				if got := payload.(AttestationRecord); got != want {
					t.Errorf("the next claim captured %+v, want %+v", got, want)
				}
				must(t, f.records.FinishLeasedOutbox(ctx, tx, next.ID, next.LeaseToken))
			})
		})
	}
}

func TestRenameRetainsTheEarlierPassThatALaterReadDidNotReplace(t *testing.T) {
	t.Parallel()
	const from, to = "acme/widgets", "Acme/Renamed"
	x := AttestationPull{Repo: from, Number: 41, Head: "read-x"}
	y := AttestationPull{Repo: "acme/zone", Number: 42, Head: "read-y"}
	withAttestationPublications(t, func(f *attestationPublicationFixture) {
		ctx := t.Context()
		must(t, f.records.PutPullRequest(ctx, f.tx, PullRequest{Issue: f.issue.Key, Repo: x.Repo,
			Number: x.Number, HeadSHA: x.Head, State: PullRequestOpen, Branch: "fix/x"}))
		f.report("pass", x)
		delivered := f.checkQueued("delivery of the pass for X", "pass", x)
		if len(delivered) != 1 {
			t.Fatalf("X's original pass = %+v, want one record", delivered)
		}
		f.report("read", y)
		f.checkQueued("delivery of the later read of Y only", "read", y)
		_, err := RenameIssueRepository(ctx, f.tx, f.issue.Key, from, to)
		must(t, err)
		delivered[0].Repo = strings.ToLower(to)
		if got := f.takeQueued(); !slices.Equal(got, delivered) {
			t.Errorf("rename queued %+v, want X's original pass under the new name: %+v", got, delivered)
		}
	})
}

func TestRenameDoesNotRepublishAnEntryWithoutASavedVerdict(t *testing.T) {
	t.Parallel()
	const from, to = "acme/widgets", "Acme/Renamed"
	pull := AttestationPull{Repo: from, Number: 41, Head: "read-x"}
	withAttestationPublications(t, func(f *attestationPublicationFixture) {
		ctx := t.Context()
		must(t, f.records.PutPullRequest(ctx, f.tx, PullRequest{Issue: f.issue.Key, Repo: from,
			Number: pull.Number, HeadSHA: pull.Head, State: PullRequestOpen, Branch: "fix/x"}))
		f.report("pass", pull)
		f.checkQueued("the original queued verdict", "pass", pull)

		tag, err := f.tx.Exec(ctx, `update task_attestations set publication_pulls = publication_pulls #- '{0,last_publication}'
			where issue = $1 and publication_pulls->0 ? 'last_publication'`, f.issue.Key)
		must(t, err)
		if tag.RowsAffected() != 1 {
			t.Fatalf("removed the saved verdict from %d rows, want one", tag.RowsAffected())
		}
		written, err := RenameIssueRepository(ctx, f.tx, f.issue.Key, from, to)
		must(t, err)
		var renamed string
		must(t, f.tx.QueryRow(ctx, `select publication_pulls->0->>'repo' from task_attestations where issue = $1`, f.issue.Key).Scan(&renamed))
		if renamed != strings.ToLower(to) {
			t.Fatalf("saved publication repository = %q, want %q", renamed, strings.ToLower(to))
		}
		if queued := f.takeQueued(); written.AttestationsQueued != 0 || len(queued) != 0 {
			t.Errorf("rename queued %d writes %+v, want none without a saved verdict", written.AttestationsQueued, queued)
		}
	})
}

func TestAnAttestationWithoutAStepDoesNotBorrowOneOnRename(t *testing.T) {
	t.Parallel()
	const from, to = "acme/widgets", "Acme/Renamed"
	x := AttestationPull{Repo: from, Number: 41, Head: "read-x"}
	withAttestationPublications(t, func(f *attestationPublicationFixture) {
		ctx := t.Context()
		must(t, f.records.PutPullRequest(ctx, f.tx, PullRequest{Issue: f.issue.Key, Repo: x.Repo,
			Number: x.Number, HeadSHA: x.Head, State: PullRequestOpen, Branch: "fix/x"}))
		f.report("pass", x)
		published := f.checkQueued("deliver the identified pass", "pass", x)
		a, err := f.records.Attestations(ctx, f.tx, f.issue.Key, f.issue.Generation)
		must(t, err)
		if len(a) != 1 || a[0].Step == "" {
			t.Fatalf("initial evidence = %+v, want one verdict with a step", a)
		}
		unidentified := a[0]
		unidentified.Attempt++
		unidentified.Entry++
		unidentified.Step, unidentified.Verdict = "", "read"
		must(t, f.records.PutAttestation(ctx, f.tx, unidentified))
		current, err := f.records.Attestations(ctx, f.tx, f.issue.Key, f.issue.Generation)
		must(t, err)
		if len(current) != 1 || current[0].Step != "" || current[0].Verdict != "read" {
			t.Errorf("the unidentified report saved %+v, want a read with no borrowed step identity", current)
		}
		if got := f.takeQueued(); len(got) != 0 {
			t.Fatalf("a report with no standing run queued %+v, want no new verdict", got)
		}
		_, err = RenameIssueRepository(ctx, f.tx, f.issue.Key, from, to)
		must(t, err)
		for i := range published {
			published[i].Repo = strings.ToLower(to)
		}
		if got := f.takeQueued(); !slices.Equal(got, published) {
			t.Errorf("rename queued %+v, want only the earlier published pass: %+v", got, published)
		}
	})
}

func TestAttestationPublicationUsesTheAdjudicatedStepNotTheStandingEntry(t *testing.T) {
	t.Parallel()
	const stepID = "16aee37d-b058-49b3-98a4-164ed7e6467a"
	for _, test := range []struct {
		name, verdict, step string
		entry               int64
		noOwnOrInput        bool
	}{
		{name: "an earlier adjudicated step", step: stepID, entry: 3, verdict: "read"},
		{name: "unnamed pass", entry: 2, verdict: "pass"},
		{name: "unnamed failure", entry: 2, verdict: "fail"},
		{name: "unknown reported step", step: "b2f976d1-52fa-4b01-ac1f-000000000099", entry: 2, verdict: "pass"},
		{name: "unnamed pass without own or input pull", entry: 2, verdict: "pass", noOwnOrInput: true},
		{name: "unnamed failure without own or input pull", entry: 2, verdict: "fail", noOwnOrInput: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			withAttestationPublications(t, func(f *attestationPublicationFixture) {
				ctx, key, gen := t.Context(), f.issue.Key, f.issue.Generation
				repo := strings.ToLower(f.issue.GitHubRepo)
				input := AttestationPull{Repo: repo, Number: 41, Head: "source-a"}
				own := AttestationPull{Repo: repo, Number: 42, Head: "verified-c"}
				linked := AttestationPull{Repo: repo, Number: 43, Head: "linked-at-launch"}
				carried := AttestationPull{Repo: repo, Number: 44, Head: "carried-head"}
				f.report("pass", carried)
				earlier := f.checkQueued("the earlier pass", "pass", carried)
				a := taskOf(t, f.tx, key, gen, "a").ID
				var ownRow *PullRequest
				for _, task := range []struct {
					id   TaskID
					pull AttestationPull
					head string
				}{{a, input, input.Head}, {f.attester, own, "stale-c"}} {
					if test.noOwnOrInput {
						break
					}
					branch, err := f.records.AssignTaskBranch(ctx, f.tx, task.id)
					must(t, err)
					pr := PullRequest{Issue: key, Repo: f.issue.GitHubRepo, Number: task.pull.Number,
						Branch: branch, HeadSHA: task.head, Base: f.issue.DefaultBranch, State: PullRequestOpen}
					must(t, f.records.PutPullRequest(ctx, f.tx, pr))
					ownRow = &pr
				}
				run, err := f.records.StartRun(ctx, f.tx, f.attester, TaskPlace{Kind: PlaceStep, Position: 1}, RunStart{
					Claim: claim.Token("legion-legion-legion-208-reviewer"), StartedAt: planGivenAt, Entry: RunEntry{Entry: 2},
					Record:          func(StepRef) StepRecord { return StepRecord{ID: stepID, Role: "reviewer"} },
					PullRequestRead: true, PullRequest: ownRow, AttestationPulls: []AttestationPull{linked},
				})
				must(t, err)
				if run.Entry.Entry != 2 || run.Kept.ID != stepID {
					t.Fatalf("the run is at entry %d with step %q, want entry 2 and %q", run.Entry.Entry, run.Kept.ID, stepID)
				}
				f.entry = test.entry
				must(t, f.records.PutAttestation(ctx, f.tx, Attestation{
					Issue: key, Generation: gen, Task: "a", Attester: "c", Position: 1,
					Entry: test.entry, Attempt: 1, Step: test.step, SourceHead: input.Head, ReadHead: own.Head, Verdict: test.verdict,
				}))
				var want []AttestationPull
				if !test.noOwnOrInput {
					want = []AttestationPull{input, own}
				}
				if test.step == stepID {
					want = append(want, linked)
				}
				if test.verdict == "fail" {
					want = append(want, carried)
				}
				if test.noOwnOrInput {
					want = append(want, AttestationPull{Head: own.Head})
				}
				queued := f.checkQueued(test.name, test.verdict, want...)
				for _, write := range queued {
					if write.Step != stepID {
						t.Errorf("publication for pull %d names step %q, want %q", write.PullRequest, write.Step, stepID)
					}
				}
				if test.step != stepID {
					local, err := f.records.Attestations(ctx, f.tx, key, gen)
					must(t, err)
					if len(local) != 1 || local[0].Step != "" || local[0].ReadHead != own.Head || local[0].SourceHead != input.Head {
						t.Fatalf("the unidentified verdict was not kept locally: %+v", local)
					}
					if test.verdict == "pass" {
						if test.noOwnOrInput {
							queued = append(earlier, queued...)
						} else {
							queued = append(queued, earlier...)
						}
					}
					n, err := f.records.QueueOpenAttestations(ctx, f.tx, f.issue.Project)
					must(t, err)
					if got := f.takeQueued(); n != len(queued) || !slices.Equal(got, queued) {
						t.Errorf("boot replay without a reporting step queued %+v, want %+v", got, queued)
					}
				}
			})
		})
	}
}

type attestationPublicationFixture struct {
	t        *testing.T
	tx       pgx.Tx
	records  *Postgres
	issue    Issue
	attester TaskID
	entry    int64
}

func withAttestationPublications(t *testing.T, check func(*attestationPublicationFixture)) {
	t.Helper()
	inTx(t, migratedStore(t), func(tx pgx.Tx) { check(newAttestationPublicationFixture(t, tx)) })
}

func newAttestationPublicationFixture(t *testing.T, tx pgx.Tx) *attestationPublicationFixture {
	t.Helper()
	records, ctx := NewStore(), t.Context()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	must(t, writeIssue(ctx, tx, records, issue))
	v, tasks, steps := ownersPlan(issue.Key, gen, 1, planOwner, planGivenAt)
	tasks[0].Needs = nil
	tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: gen, Task: "c", PlanVersion: 1,
		Needs: []string{"a"}, State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}})
	steps = append(steps, PlanStep{Issue: issue.Key, Generation: gen, Task: "c", Position: 1, Role: "reviewer", Type: plan.TypeReview})
	putPlan(t, tx, v, tasks, steps)
	return &attestationPublicationFixture{
		t: t, tx: tx, records: records, issue: issue, attester: taskOf(t, tx, issue.Key, gen, "c").ID,
	}
}

func (f *attestationPublicationFixture) report(verdict string, pulls ...AttestationPull) {
	f.t.Helper()
	f.reportAt(verdict, "joined-c", pulls...)
}

func (f *attestationPublicationFixture) reportAt(verdict, head string, pulls ...AttestationPull) {
	f.t.Helper()
	f.entry++
	stepID := fmt.Sprintf("16aee37d-b058-49b3-98a4-%012d", f.entry)
	ctx := f.t.Context()
	run, err := f.records.StartRun(ctx, f.tx, f.attester, TaskPlace{Kind: PlaceStep, Position: 1}, RunStart{
		Claim: claim.Token("legion-legion-legion-208-reviewer"), StartedAt: planGivenAt, Entry: RunEntry{Entry: f.entry},
		Record:          func(StepRef) StepRecord { return StepRecord{ID: stepID, Role: "reviewer"} },
		PullRequestRead: true, AttestationPulls: pulls,
	})
	must(f.t, err)
	must(f.t, f.records.PutAttestation(ctx, f.tx, Attestation{
		Issue: f.issue.Key, Generation: f.issue.Generation, Task: "a", Attester: "c", Position: 1, Entry: f.entry,
		Step: stepID, Attempt: int(f.entry), SourceHead: "source-a", ReadHead: head, Verdict: verdict,
		Report: fmt.Sprintf("b2f976d1-52fa-4b01-ac1f-%012d", f.entry),
	}))
	end(f.t, f.tx, run.Ref)
}

// takeQueued consumes the batch so the next assertion sees only the next publication or replay.
func (f *attestationPublicationFixture) takeQueued() []AttestationRecord {
	f.t.Helper()
	rows, err := f.tx.Query(f.t.Context(), `with sent as (
		delete from outbox where issue = $1 and kind = $2 returning payload
	) select payload from sent order by payload->>'repo', (payload->>'pull_request')::int`,
		f.issue.Key, string(OutboxKindAttestationRecord))
	must(f.t, err)
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (AttestationRecord, error) {
		var payload []byte
		var a AttestationRecord
		if err := row.Scan(&payload); err != nil {
			return a, err
		}
		err := json.Unmarshal(payload, &a)
		return a, err
	})
	must(f.t, err)
	return writes
}

func (f *attestationPublicationFixture) checkQueued(source, verdict string, want ...AttestationPull) []AttestationRecord {
	f.t.Helper()
	writes := f.takeQueued()
	var got []AttestationPull
	for _, a := range writes {
		if a.Verdict != verdict || a.Entry != f.entry || a.Generation != f.issue.Generation || a.Task != "a" || a.Attester != "c" || a.Place != 1 {
			f.t.Errorf("%s queued a different verdict or attestation key: %+v", source, a)
		}
		got = append(got, AttestationPull{Repo: a.Repo, Number: a.PullRequest, Head: a.ReadHead})
	}
	if !slices.Equal(got, want) {
		f.t.Errorf("%s queued %s for %+v, want %+v", source, verdict, got, want)
	}
	return writes
}

// A run carried into a later generation gives its verdict there, a generation it did not start in.
// The verdict names that run's step record, read from the generation the run started in, and so
// does the row queued onto Dispatch. Its control: the lookup read in the verdict's generation alone,
// under which the verdict names no step record and Dispatch never holds it.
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

// The boot queues the write onto Dispatch of each attestation an open issue of the project holds at
// its current generation that names its step record and that no queued row already writes: an
// attestation whose row left the queue reaches Dispatch again without its step running again. A row
// that names no step record, as an earlier release wrote it, stays local, and so does an
// attestation of an earlier generation, of a done issue or of another project's issue. A second
// boot while the first boot's row is still queued queues nothing more. Once that row has gone, a
// later boot queues it again, which Dispatch takes as the fact it holds.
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
		// Rows with no outbox row: four that name their run, and one of the open issue's current
		// generation that names none.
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
