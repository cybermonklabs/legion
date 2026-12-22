package workflowcore_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// An apply inside a fact of the engine a handler opened, as the engine's pull request handlers
// raise the core's event, leaves that fact's settle to the handler: the run of the step the apply
// moved its task past is still open after the apply, and the handler's own settle ends it.
func TestAnApplyInsideAHandlersFactLeavesItsSettleToTheHandler(t *testing.T) {
	t.Parallel()
	r, _ := planned(t)
	handler := engine.New(record.NewStore(), engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	openPlanner := func(ctx context.Context, tx pgx.Tx) int {
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from step_starts where issue = $1 and role = 'planner' and run = 'open'`, issueKey).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var inside, settled int
	if err := store.TransactScoped(t.Context(), r.facts, "a handler's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		fact := handler.OpenFact(ctx)
		if _, err := r.scripted(func(s *workflow.State) {
			s.Tasks[0].State = workflow.TaskDone
		}).Apply(fact, issueKey, "inside", workflowcore.Event(issueKey, workflow.Event{})); err != nil {
			return err
		}
		inside = openPlanner(fact, tx)
		if err := handler.SettleFact(fact, tx); err != nil {
			return err
		}
		settled = openPlanner(fact, tx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if inside != 1 || settled != 0 {
		t.Fatalf("the planner's open runs = %d after the apply and %d after the handler's settle, want 1 and 0", inside, settled)
	}
}
