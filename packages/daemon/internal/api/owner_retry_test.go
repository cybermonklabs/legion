package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// workflowHarness is the harness of the owner's tests, the entry harness's (newEntryHarness).
func workflowHarness(t *testing.T) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	return newEntryHarness(t)
}

func failedOwner(t *testing.T, at func(*testing.T, *harness)) *harness {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: h.supervisor, BootTokens: h.tokens,
		Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: records, Releaser: h.runtime, Trees: h.store, Handlers: []intake.Handler{engine},
	}).Handler
	refusal := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptSpawn(refusal, refusal, refusal)
	if answer := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); answer.Code != http.StatusInternalServerError {
		t.Fatalf("spawn = %d %s, want 500", answer.Code, answer.Body)
	}
	if got := h.stored(architectToken).State; got != supervise.StateFailed {
		t.Fatalf("owner = %s, want failed", got)
	}
	at(t, h)
	return h
}

func ownerStepsOf(t *testing.T, h *harness, issue string) []record.Notice {
	t.Helper()
	rows, err := h.store.Pool().Query(t.Context(), `select payload from outbox where issue=$1 and kind='notice' and payload->>'kind'=$2 order by id`, issue, string(record.OwnerStepNotice))
	if err != nil {
		t.Fatal(err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	notices := make([]record.Notice, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &notices[i]); err != nil {
			t.Fatal(err)
		}
	}
	return notices
}

// openUncountedRun gives old the uncounted run an older release's run becomes once the stored-run
// migration gives it its real task: it deletes old's start row and opens run 0 of its task at its
// place, keeping its claim and its kept work.
func openUncountedRun(t *testing.T, h *harness, old record.Run) {
	t.Helper()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from step_starts where issue=$1 and generation=$2 and task=$3 and kind=$4 and place=$5 and starts=$6`,
			old.Ref.Issue(), old.Ref.Generation(), old.Ref.Task().String(), old.Ref.Kind(), old.Ref.Position(), old.Ref.Starts()); err != nil {
			return err
		}
		_, err := record.NewStore().OpenUncountedStep(ctx, tx, old.Ref.Task(), old.Ref.Place().TaskPlace(), record.RunStart{
			Claim: old.Claim, Record: func(ref record.StepRef) record.StepRecord {
				kept := old.Kept
				kept.ID = workflow.StepID(old.Ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
				return kept
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheOperatorsRetryOfAFailedOwnerAtItsStepTellsItTheStepAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		at        func(*testing.T, *harness)
		count     int
		uncounted bool
	}{
		{"tester:owner", func(t *testing.T, h *harness) {
			seedIssueAt(t, h, "LEGION-208", phase.Admitted)
			seedOwnerPlan(t, h, "LEGION-208", "tester:owner", record.ReportedPlace(1))
		}, 1, false},
		{"default owner acceptance at run zero", func(t *testing.T, h *harness) {
			seedIssueAt(t, h, "LEGION-208", phase.Accepting)
			openUncountedRun(t, h, ownerRunAt(t, h, "LEGION-208", "default", 5))
		}, 1, true},
		{"admitted is not an owner step", func(t *testing.T, h *harness) {
			seedIssueAt(t, h, "LEGION-208", phase.Admitted)
		}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := failedOwner(t, tc.at)
			before := len(h.runtime.CallsOf("Spawn"))
			answer := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/retry", nil)
			if answer.Code != http.StatusAccepted {
				t.Fatalf("retry = %d %s, want 202", answer.Code, answer.Body)
			}
			told := ownerStepsOf(t, h, "LEGION-208")
			if len(told) != tc.count {
				t.Fatalf("retry queued %+v, want %d owner steps", told, tc.count)
			}
			for _, notice := range told {
				if !strings.Contains(notice.Reason, "the operator retried this phase's worker") {
					t.Fatalf("retry task missing: %+v", notice)
				}
				if tc.uncounted && (notice.OwnerStep == nil || notice.OwnerStep.Task != "default" || notice.OwnerStep.Kind != record.PlaceStep || notice.OwnerStep.Place != 5 || notice.OwnerStep.Starts != 0) {
					t.Fatalf("retry tells %+v, want default acceptance run zero", notice.OwnerStep)
				}
			}
			if got := len(h.runtime.CallsOf("Spawn")); got != before+1 {
				t.Fatalf("spawns = %d, want %d", got, before+1)
			}
		})
	}
}
