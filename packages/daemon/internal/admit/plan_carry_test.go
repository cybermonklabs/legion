package admit

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func planRecordsOf(t *testing.T, pool *pgxpool.Pool, issue string) []record.PlanRecord {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindPlanRecord), issue)
	if err != nil {
		t.Fatalf("read the plan records of %s: %v", issue, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the plan records of %s: %v", issue, err)
	}
	var plans []record.PlanRecord
	for _, payload := range payloads {
		var plan record.PlanRecord
		if err := json.Unmarshal(payload, &plan); err != nil {
			t.Fatalf("decode a plan record of %s: %v", issue, err)
		}
		plans = append(plans, plan)
	}
	return plans
}

// retainedPlanRecord is the plan of key's run at generation as its plan rows hold it, read in the form
// of the plan record with the fields workflow's planNode writes: its source, its document, and each
// task with its block, its steps, its needs and, where the plan attests per task, its attesters. The
// daemon queues no positional plan record for a task-synchronized issue (workflow.Engine.WritePlan),
// so a run's plan is the one its rows hold.
func retainedPlanRecord(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) record.PlanRecord {
	t.Helper()
	stored := storedPlanAt(t, pool, key, generation)
	if stored == nil {
		t.Fatalf("%s holds no plan at generation %d", key, generation)
	}
	held := record.PlanRecord{ID: workflow.PlanID(key, generation), Generation: generation, Source: record.PlanSourceDefault}
	if stored.Version.Source == record.PlanSourceOwner {
		held.Source = record.PlanSourceOwner
		held.PlanDocument = &record.PlanDocument{ArtifactID: stored.Version.ArtifactID, Version: stored.Version.Version}
	}
	for _, task := range stored.Tasks {
		needs := append([]string{}, task.Needs...)
		held.Tasks = append(held.Tasks, record.PlanRecordTask{ID: task.Task, BlockID: task.BlockID,
			Steps: plan.Words(record.NamedSteps(stored.Steps[task.Task])), Needs: &needs})
	}
	if stored.TaskAttestations {
		attesters := stored.PlanAttesters()
		for i := range held.Tasks {
			list := attesters[held.Tasks[i].ID]
			if list == nil {
				list = []record.PlanAttester{}
			}
			held.Tasks[i].Attesters = &list
		}
	}
	return held
}

// A root whose linger ended hands its unfinished child over, and the child's new run as a tree of its
// own carries its plan: the default steps, or its owner's plan. The hand-over arrives as Dispatch's
// event of the daemon's own write of todo (workflow.Engine.handOver), which changes the child's status,
// so the event proves the move back to todo that admission's hand-over re-admits on. The new run's plan
// is the one its rows hold at generation 2; no positional plan record is queued over the Dispatch task
// plan.
func TestACarriedRootsNewRunWritesItsPlan(t *testing.T) {
	t.Parallel()
	const oldRoot, root = "LEGION-700", "LEGION-301"
	for _, tc := range []struct {
		name   string
		owners bool
		want   record.PlanRecord
	}{
		{name: "the default steps", want: record.PlanRecord{ID: workflow.PlanID(root, 2), Generation: 2, Source: "default",
			Tasks: []record.PlanRecordTask{{ID: "default", Steps: []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}, Needs: &[]string{}}}}},
		{name: "the owner's plan", owners: true, want: record.PlanRecord{ID: workflow.PlanID(root, 2), Generation: 2, Source: "owner",
			PlanDocument: &record.PlanDocument{ArtifactID: "plan-artifact", Version: 2},
			Tasks:        []record.PlanRecordTask{{ID: "a", Steps: []string{"implementer", "reviewer", "acceptance:owner"}, Needs: &[]string{}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			until := fixedNow.Add(-time.Minute)
			parent := oldRoot
			putIssue(t, pool, record.Issue{Key: oldRoot, Tree: oldRoot, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Project: testProject, Title: "the root whose linger ends", Phase: phase.Done,
				Generation: 1, Status: "done", LingerUntil: &until})
			putIssue(t, pool, record.Issue{Key: root, Tree: oldRoot, Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Project: testProject, Title: "a carried root", Phase: phase.Accepting,
				Generation: 1, Status: "needs_review", Rank: "A", LastDispatchSeq: 1})
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutHandover(context.Background(), tx, record.Handover{Issue: root, Tree: oldRoot, Generation: 1}); err != nil {
					t.Fatalf("fence the hand-over of %s: %v", root, err)
				}
				if tc.owners {
					seedOwnersPlanAtAcceptance(t, tx, root, architectClaim(t, oldRoot))
				}
			})

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "todo", StatusChanged: true, Title: root, Parent: oldRoot, Rank: "A", HandedOver: true, DaemonActor: true}, admission.engine)

			if stands := issue(t, pool, root); stands.Tree != root || stands.Generation != 2 || stands.Phase != phase.Accepting {
				t.Fatalf("the carried root after the hand-over = %#v, want a tree of its own at generation 2 in accepting: the case's premise", stands)
			}
			if plans := planRecordsOf(t, pool, root); len(plans) != 0 {
				t.Fatalf("the carry queued the positional plans %+v over the Dispatch task plan, want none", plans)
			}
			if held := retainedPlanRecord(t, pool, root, 2); !reflect.DeepEqual(held, tc.want) {
				t.Fatalf("the plan of the carried root's new run = %+v, want %+v", held, tc.want)
			}
		})
	}
}

func seedOwnersPlanAtAcceptance(t *testing.T, tx pgx.Tx, key string, givenBy claim.Token) {
	t.Helper()
	ctx := context.Background()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: givenBy, GivenAt: fixedNow}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
	roles := plan.BuiltinRoles()
	var steps []record.PlanStep
	for i, step := range []plan.Step{{Role: "implementer"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"}} {
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "a", Position: i + 1, Role: step.Role, AgentKey: step.Key,
			Type: roles[step.Role].Type})
	}
	if err := replaceSeededPlan(ctx, tx, record.NewStore(), key, v, []record.PlanTask{task}, steps, phase.Accepting); err != nil {
		t.Fatalf("stand task a of %s at its acceptance on its owner's plan: %v", key, err)
	}
}
