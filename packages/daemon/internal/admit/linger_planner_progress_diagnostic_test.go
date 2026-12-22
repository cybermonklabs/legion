package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestRootLingerEndsNonExemptMemberRunsBeforeTheNextFact(t *testing.T) {
	for _, tc := range []struct {
		name  string
		leave bool
	}{{"live-tree-control", false}, {"root-parks-before-the-report", true}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			steps := config.DesignGateRootIssues.Steps()
			admission := newAdmissionWithSteps(t, 3, steps, log)
			engine := workflow.New(record.NewStore(), workflow.Config{
				Project: testProject, Repositories: testRepositories, Steps: steps,
				Linger: time.Hour, Clock: func() time.Time { return fixedNow },
			}, log, workflowtest.Core)
			admission.engine = engine
			ctx := context.Background()
			const root, child = "LEGION-4801", "LEGION-4802"
			edge := func(id, key, parent, status string, seq int64) {
				t.Helper()
				result, err := applyRankedFact(t, ctx, pool, "dispatch", id, intake.DispatchIssue{
					Key: key, Parent: parent, Status: status, Title: key, Rank: "A", Type: "issue.updated",
					Seq: seq, ResolvedRepo: "acme/widgets", HandedOver: handed,
				}, engine, admission)
				if err != nil || result.Refusal != nil {
					t.Fatalf("%s: refusal=%+v err=%v", id, result.Refusal, err)
				}
			}
			edge("root-todo", root, "", "todo", 1)
			registered, err := applyRankedFact(t, ctx, pool, "api", "root-gate-approved", intake.GateRegistered{
				Issue: root, ArtifactID: "4f2a9c1e-8b3d-4e7f-9a60-2c5d8e1b7f34",
				Version: 1, ApprovedVersion: 1, ApprovedMark: record.EventMark{Seq: 2, At: fixedNow}, ReviewedBy: alice,
			}, engine, admission)
			if err != nil || registered.Refusal != nil {
				t.Fatalf("approve root design: refusal=%+v err=%v", registered.Refusal, err)
			}
			if got := issue(t, pool, root); got.Phase != phase.Planning || got.Lingers() {
				t.Fatalf("approved root must have started its planning before its child: phase=%s linger=%t", got.Phase, got.Lingers())
			}
			edge("child-todo", child, root, "todo", 1)
			tick(t, pool, admission, "admit-child")
			before := issue(t, pool, child)
			if before.Tree != root || before.Phase != phase.Planning || !record.InWorkflow(before) {
				t.Fatalf("admitted child = %+v, want a child planning in the live tree", before)
			}
			planner := roleToken(t, child, claim.RolePlanner)
			readRun := func() (record.Run, bool) {
				t.Helper()
				var run record.Run
				var found bool
				inTx(t, pool, func(tx pgx.Tx) {
					var err error
					run, found, err = record.NewStore().RunOfClaim(ctx, tx, child, before.Generation, planner)
					if err != nil {
						t.Fatal(err)
					}
				})
				return run, found
			}
			run, found := readRun()
			if !found || run.Mark != record.RunOpen || run.Entry.Entry == 0 || phaseStarts(t, pool, child, claim.RolePlanner, phase.Planning) == 0 {
				t.Fatalf("want an open numbered planner run from admission, got %+v (found %t)", run, found)
			}
			if tc.leave {
				edge("root-backlog", root, "", "backlog", 2)
				parked := issue(t, pool, root)
				if !parked.Lingers() {
					t.Fatalf("the root left the workflow without the required lingering state: %+v", parked)
				}
				inTx(t, pool, func(tx pgx.Tx) {
					open, err := record.NewStore().OpenRuns(ctx, tx, []string{child})
					if err != nil {
						t.Fatal(err)
					}
					if len(open) != 0 {
						t.Fatalf("the root's linger fact left %d non-exempt member runs open (first role %s, entry %d)",
							len(open), open[0].Role, open[0].Entry.Entry)
					}
				})
				now := issue(t, pool, child)
				standing, standingFound := readRun()
				if now.Tree != root || now.Generation != before.Generation || now.Phase != phase.Planning || !standingFound || standing.Mark != record.RunEnded || standing.Entry.Entry != run.Entry.Entry {
					t.Fatalf("the real root leave must end the actual planner entry before a later report: child=%+v planner=%+v (found %t)", now, standing, standingFound)
				}
			}
			result, err := applyRankedFact(t, ctx, pool, "api", "planner-handoff", intake.HandoffComplete{
				Issue: child, Role: claim.RolePlanner, Claim: planner, Generation: before.Generation,
				Serving: before.Generation, Entry: run.Entry.Entry, Commit: "h1", Summary: "planned",
				HandoffRecord: "planner-handoff", HandoffVersion: 1, Report: `{"head":"h1"}`, Session: "planner-session",
			}, engine, admission)
			if err != nil {
				t.Fatal(err)
			}
			after := issue(t, pool, child)
			old, oldFound := readRun()
			starts := phaseStarts(t, pool, child, claim.RoleImplementer, phase.Implementing)
			if tc.leave {
				if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "TREE_LINGERING" ||
					result.Unspent || after.Phase != phase.Planning || starts != 0 || !oldFound || old.Mark != record.RunEnded {
					t.Fatalf("want spent TREE_LINGERING without a new start: refusal=%+v unspent=%t phase=%s starts=%d run=%+v (found %t)",
						result.Refusal, result.Unspent, after.Phase, starts, old, oldFound)
				}
				return
			}
			if result.Refusal != nil || after.Phase != phase.Implementing || starts != 1 {
				t.Fatalf("live branch must take the planner report: refusal=%+v phase=%s starts=%d", result.Refusal, after.Phase, starts)
			}
		})
	}
}
