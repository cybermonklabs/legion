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
