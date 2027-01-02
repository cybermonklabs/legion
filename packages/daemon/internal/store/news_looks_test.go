package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A look at the news leaves an agent to a typed task that it has not taken, and passes by one whose claim is gone. Each
// write that ends such a state queues one look, and no other write queues any.
func TestEachWriteThatLetsAnAgentTakeNewsQueuesOneLook(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	c, err := st.AdmitClaim(ctx, supervise.Claim{Token: "legion-legion-legion-209-implementer", Project: "legion", Tree: rootIssue,
		Issue: childIssue, Role: claim.RoleImplementer, State: supervise.StateQueued, Generation: 2, ServingGeneration: 2})
	if err != nil {
		t.Fatal(err)
	}
	var trees []string
	st.QueueNewsLooks(func(_ context.Context, _ pgx.Tx, tree string) error { trees = append(trees, tree); return nil })
	_ = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	state := func(state supervise.ClaimState) func() error {
		return func() error {
			c.State = state
			_, err := st.PutClaim(ctx, c)
			return err
		}
	}
	for _, step := range []struct {
		name  string
		write func() error
		looks int
	}{
		{name: "a task is queued"},
		{name: "the agent takes it", looks: 1},
		{name: "the task it took is saved again"},
		{name: "the task it took is retired"},
		{name: "another task is queued"},
		{name: "that task is retired before the agent takes it", looks: 1},
		{name: "the claim fails", write: state(supervise.StateFailed)},
		{name: "the claim comes back", write: state(supervise.StateQueued), looks: 1},
		{name: "the claim is saved again", write: state(supervise.StateQueued)},
		{name: "a third task is queued"},
		{name: "a stop retires it", looks: 1},
		{name: "the stop is lifted", write: func() error { return st.LiftClaimStop(ctx, c.Token, 7) }, looks: 1},
	} {
		trees = nil
		if err := step.write(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if len(trees) != step.looks || step.looks == 1 && trees[0] != rootIssue {
			t.Errorf("%s: looks at the news of %q were queued, want %d of %s", step.name, trees, step.looks, rootIssue)
		}
	}
}
