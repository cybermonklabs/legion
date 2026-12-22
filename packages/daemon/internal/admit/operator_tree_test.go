package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The operator can run a tree of its own under the key of a root waiting for its slot: the root's
// promotion waits on the operator's lifetime (TestAnOperatorTreeHoldsOnlyItsOwnWorkflowRootsAdmission).
// That tree's claims and pod carry the root's tokens and names, so when the waiting root leaves the
// workflow — a person parks it in icebox, or someone moves it to a running tree's status and
// admission releases it — the workflow's record goes to done and nothing acts on the operator's
// tree: no suspend, no IssueSuspend, no linger close. A person's backlog keeps the root in the
// workflow (R36 of dispatch://INFRA-3570/spec) and queues no backlog stop either, since nothing of
// the workflow's runs under that key to stop, and a stop would end the operator's sessions and
// suspend its pod. A person's backlog of the root's Dispatch parent is the same backlog to the root,
// which Dispatch's event of the root carries as its ancestor bit (intake.DispatchIssue
// .AncestorInBacklog); the engine records that bit before any handler can consume the event
// (workflow's observeAncestorInBacklog), and the stop it would queue there spares the operator's
// tree too. Set back to todo with the label, or shown with its parent out of backlog, the root
// waits again behind the operator's lifetime: re-admitted at the next generation after a leave, at
// its own generation after the backlog.
func TestAWaitingRootLeavingTheWorkflowLeavesTheOperatorsTreeUnderItsKeyAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, actor, status string
		// leaves is whether the move takes the root out of the workflow, and generation the one it
		// waits at once set back to todo. ancestor is whether the move is a backlog of the root's
		// Dispatch parent, which Dispatch shows on the root as its ancestor bit, and not a move of
		// the root's own status.
		leaves, ancestor bool
		generation       uint64
	}{
		{name: "a person's icebox", status: "icebox", leaves: true, generation: 2},
		{name: "an outside session's in_progress", actor: "ses-outsider", status: "in_progress", leaves: true, generation: 2},
		{name: "a person's backlog", status: "backlog", generation: 1},
		{name: "a person's backlog of its Dispatch parent", status: "todo", ancestor: true, generation: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedSlotted(t, pool, "LEGION-1", "A")
			seedWaiting(t, pool, "LEGION-OPS", "B")
			if _, err := pool.Exec(context.Background(), `insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', 'LEGION-OPS', 1, 'operator')`); err != nil {
				t.Fatal(err)
			}

			inBacklog, outOfBacklog := true, false
			moved := intake.DispatchIssue{Key: "LEGION-OPS", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: tc.status, Title: "LEGION-OPS", Rank: "B", HandedOver: true, ActorSession: tc.actor}
			if tc.ancestor {
				moved.AncestorInBacklog = &inBacklog
			}
			apply(t, pool, admission, "moved", moved, engine)
			got := issue(t, pool, "LEGION-OPS")
			if tc.ancestor && !got.AncestorInBacklog {
				t.Fatalf("fixture: LEGION-OPS after its parent's backlog = %#v, want the ancestor bit recorded; this case proves nothing of that backlog", got)
			}
			if tc.leaves && (got.Phase != phase.Done || got.LingerUntil != nil || got.Status != tc.status) {
				t.Fatalf("LEGION-OPS after the %s = %#v, want it out of the workflow at phase done, not lingering", tc.status, got)
			}
			if !tc.leaves && (got.Phase != phase.Admitted || got.LingerUntil != nil || got.DispatchStatus != tc.status || got.BacklogAt != nil) {
				t.Fatalf("LEGION-OPS after the %s = %#v, want it waiting at admitted in the workflow, Dispatch showing %s, with no backlog stop under way", tc.status, got, tc.status)
			}
			for _, effect := range effects(t, pool) {
				if effect.issue != "LEGION-OPS" {
					continue
				}
				switch payload := effect.payload.(type) {
				case record.SuperviseRequest, record.IssueSuspend, record.LingerClose, record.BacklogStop:
					t.Fatalf("queued %T %#v for LEGION-OPS, want nothing that acts on the operator's tree", payload, payload)
				}
			}
			var authority string
			var cleanup bool
			if err := pool.QueryRow(context.Background(), `select authority, cleanup_started from tree_lifecycles where project = 'legion' and tree = 'LEGION-OPS'`).Scan(&authority, &cleanup); err != nil {
				t.Fatal(err)
			}
			if authority != "operator" || cleanup {
				t.Fatalf("LEGION-OPS's lifecycle = %s, cleanup started %t; want the operator's, untouched", authority, cleanup)
			}

			// The running tree finishes, freeing its slot; then the root is set back to todo with the
			// label, or Dispatch shows its parent out of backlog: it waits again, behind the operator's
			// lifetime, and starts nothing.
			apply(t, pool, admission, "first-done", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: "LEGION-1", Rank: "A", HandedOver: true}, engine)
			queued := intake.DispatchIssue{Key: "LEGION-OPS", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "LEGION-OPS", Rank: "B", HandedOver: true}
			if tc.ancestor {
				queued.AncestorInBacklog = &outOfBacklog
			}
			apply(t, pool, admission, "queued-again", queued, engine)
			if got := issue(t, pool, "LEGION-OPS"); got.Phase != phase.Admitted || got.Generation != tc.generation {
				t.Fatalf("LEGION-OPS set back to todo = %#v, want it admitted at generation %d", got, tc.generation)
			}
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{"LEGION-OPS"})
			if started := architectStarts(t, pool, "LEGION-OPS"); started != 0 {
				t.Fatalf("architect starts for LEGION-OPS = %d, want none while the operator holds its tree", started)
			}
		})
	}
}
