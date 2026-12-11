package workflow

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestWorkflowStepClockUsesCompletedPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Planning)
	var issue, role, ended string
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, current record.Issue) error {
		ctx = metrics.WithStepEnded(ctx, func(i, r, p string, _ time.Time) { issue, role, ended = i, r, p })
		s, err := firstScope(ctx, tx, engine, current)
		if err != nil { return err }
		return engine.transition(ctx, tx, s, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{}, nil, "")
	})
	if issue != root.Key || role != "implementer" || ended != "planning" {
		t.Fatalf("clock entry = (%q, %q, %q), want (%q, implementer, planning)", issue, role, ended, root.Key)
	}
}

func TestWorkflowCountsCommittedPhaseChanges(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Planning)
	engine.cfg.Metrics = metrics.New("LEGION", metrics.BuildInfo{Version: "test", Commit: "test"}, metrics.Sets{Phases: []string{"planning", "implementing"}})
	abort := errors.New("rollback")
	for _, rollback := range []bool{true, false} {
		err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			current, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil { return err }
			current.Phase = phase.Implementing
			if err := engine.WriteIssue(ctx, tx, *current); err != nil { return err }
			if rollback { return abort }
			return nil
		})
		if rollback && !errors.Is(err, abort) || !rollback && err != nil { t.Fatalf("write: %v", err) }
		w := httptest.NewRecorder()
		engine.cfg.Metrics.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		want := `legion_phase_changes_total{project="LEGION",to="implementing"} 0`
		if !rollback { want = `legion_phase_changes_total{project="LEGION",to="implementing"} 1` }
		if !strings.Contains(w.Body.String(), want) { t.Fatalf("missing %s in %s", want, w.Body.String()) }
	}
}

func TestWorkflowCountsHeadMovesAndReasks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Reviewing)
	engine.cfg.Metrics = metrics.New("LEGION", metrics.BuildInfo{Version: "test", Commit: "test"}, metrics.Sets{Phases: []string{"reviewing"}})
	fact := intake.PullRequestSynchronized{Repo: root.Repo, Number: 42, Branch: "legion/" + root.Key, Before: "head", HeadSHA: "next"}
	for _, id := range []string{"head-1", "head-duplicate"} {
		if _, err := intake.ApplyFact(context.Background(), pool, "github", id, fact, engine, admissionStub{}); err != nil { t.Fatal(err) }
	}
	w := httptest.NewRecorder()
	engine.cfg.Metrics.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{`legion_head_moves_total{phase="reviewing",project="LEGION"} 1`, `legion_review_reasks_total{project="LEGION"} 1`} {
		if !strings.Contains(w.Body.String(), want) { t.Errorf("missing %s in %s", want, w.Body.String()) }
	}
}
