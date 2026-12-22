package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAuxiliaryHandoffUsesOnlyItsOwnEntryAndStoredRead(t *testing.T) {
	const key = "LEGION-208"
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, key, phase.Implementing)
	seedTwoTasks(t, h, key)
	worker := newLiveClaim(t, h, key, claim.RoleTester)
	records := record.NewStore()
	at := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		if err := records.MoveTask(ctx, tx, a.ID, at, record.TaskDone); err != nil {
			return err
		}
		if old, found, err := records.LatestRun(ctx, tx, key, at.StepPlace("a")); err != nil {
			return err
		} else if found {
			if _, _, err := records.EndRun(ctx, tx, old.Ref, headSHA); err != nil {
				return err
			}
		}
		_, err = records.StartRun(ctx, tx, a.ID, at, record.RunStart{Claim: worker.token, StartedAt: time.Now().UTC(),
			Entry:         record.RunEntry{Entry: 2, Task: "extra attestation"},
			AuxiliaryRead: &record.AuxiliaryRead{Head: headSHA, Inputs: map[string]string{"input": pushedSHA}},
			Record:        func(record.StepRef) record.StepRecord { return record.StepRecord{} }})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	report := func() *intake.AttestationRead {
		completion(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "The extra test passes.",
			Verdict: "pass", Commit: headSHA, Report: worker.report("test", 1)}))
		f := lastCompletion(t, facts)
		if f.Task != "a" || f.Entry != 2 || f.Claim != worker.token {
			t.Fatalf("completion reached the wrong run: %+v", f)
		}
		return f.AttestationRead
	}
	take := func(id string, entry int64) {
		deliverPhaseTask(t, h, worker.token, id, "run t", phase.Testing, entry, 1)
		machine, ok := h.supervisor.Machine(worker.token)
		if !ok {
			t.Fatal("no tester machine")
		}
		if err := machine.Handle(t.Context(), supervise.StreamTurnStart{Claim: worker.token, DeliveryID: id}); err != nil {
			t.Fatal(err)
		}
	}
	take("outbox:ordinary", 1)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "The ordinary test passed.",
		Verdict: "pass", Commit: headSHA, Report: worker.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	if n := len(facts.recorded()); n != 0 {
		t.Fatalf("old entry wrote %d facts", n)
	}
	take("outbox:auxiliary", 2)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "The extra test failed.",
		Verdict: "fail", FailedTasks: []string{"input"}, Commit: headSHA, ReturnTo: new(1),
		Report: worker.report("test", 1)}), http.StatusBadRequest, "AUXILIARY_RETURN_TO_FORBIDDEN")
	if len(facts.recorded()) != 0 {
		t.Fatal("the extra report with a return destination was recorded")
	}
	want := &intake.AttestationRead{Task: "a", Position: 2, Entry: 2, Head: headSHA, Inputs: map[string]string{"input": pushedSHA}}
	if got := report(); !reflect.DeepEqual(got, want) {
		t.Fatalf("read on entry 2 = %+v, want %+v", got, want)
	}
}

func TestAuxiliaryHandoffRecordsTheVerdictAndReturnsOnlyFailedWork(t *testing.T) {
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			const key, entry = "LEGION-211", 2
			h, _, worker, req := attestationHandoffFixture(t, claim.RoleReviewer, nil)
			records := record.NewStore()
			at := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			var extra record.Run
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, key, 1, "c")
				ordinary, found, err := records.RunOfClaim(ctx, tx, key, 1, worker.token)
				if err != nil {
					return err
				}
				if !found {
					t.Fatal("the fixture did not open an ordinary review run")
				}
				if _, _, err := records.EndRun(ctx, tx, ordinary.Ref, req.Commit); err != nil {
					return err
				}
				if err := records.MoveTask(ctx, tx, task, at, record.TaskDone); err != nil {
					return err
				}
				opened := time.Now().UTC()
				extra, err = records.StartRun(ctx, tx, task, at, record.RunStart{
					Claim: worker.token, StartedAt: opened,
					Entry:         record.RunEntry{Entry: entry, Task: "Check A and B again."},
					AuxiliaryRead: &record.AuxiliaryRead{Head: req.Commit, Inputs: map[string]string{"a": "source-a", "b": "source-b"}},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()),
							Task: "c", Step: 1, Kind: record.PlaceStep, Role: "reviewer", Agent: string(worker.token), Generation: 1, StartedAt: &opened}
					},
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			worker.worksTask(t, supervise.RequestDeliver{ID: "outbox:extra-review", Task: extra.Entry.Task,
				Phase: phase.Reviewing, Generation: 1, Entry: entry, Role: claim.RoleReviewer, PlanTask: "c"})

			req.GrantID = worker.grant(t)
			req.Report = worker.report("review", 2)
			req.Summary = "The extra review is complete."
			if verdict == "pass" {
				refused(t, h.complete(req), http.StatusBadRequest, "STEP_VERDICT_REQUIRED")
			}
			req.Verdict = verdict
			wantState, wantPass := record.TaskPassed, 0
			if verdict == "fail" {
				req.FailedTasks = []string{"a"}
				wantState, wantPass = record.TaskRunning, 1
			}
			completion(t, h.complete(req))

			report := h.writtenRecord(req.Report)
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				got, err := records.Attestations(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				want := []record.Attestation{
					{Issue: key, Generation: 1, Task: "a", Attester: "c", Position: 1, Entry: entry, SourceHead: "source-a", ReadHead: "joined-head", Verdict: verdict, Report: report.ID},
					{Issue: key, Generation: 1, Task: "b", Attester: "c", Position: 1, Entry: entry, SourceHead: "source-b", ReadHead: "joined-head", Verdict: "pass", Report: report.ID},
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("stored attestations = %+v, want %+v", got, want)
				}
				plan, err := records.Plan(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				a, _ := plan.TaskOf("a")
				b, _ := plan.TaskOf("b")
				c, _ := plan.TaskOf("c")
				if a.State != wantState || a.Place != at || a.Counts.Pass != wantPass {
					t.Errorf("task a = %s at %+v, pass %d; want %s at its implementation step, pass %d", a.State, a.Place, a.Counts.Pass, wantState, wantPass)
				}
				if b.State != record.TaskPassed || c.State != record.TaskDone {
					t.Errorf("failure must not return b or the attester: b = %s, c = %s", b.State, c.State)
				}
				run, found, err := records.Run(ctx, tx, extra.Ref)
				if err == nil && (!found || run.Mark != record.RunEnded) {
					t.Errorf("the extra run did not end: found=%t, mark=%s", found, run.Mark)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
