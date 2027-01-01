package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const parkUpgradeRoot, parkUpgradeChild = "LEGION-208", "LEGION-209"

func TestAParkTheReleaseBeforeWroteResumesOnAMoveAndACurrentStopWaitsForTheTodo(t *testing.T) {
	t.Parallel()
	t.Run("the park the release before wrote, upgraded", func(t *testing.T) {
		t.Parallel()
		st, later := storeBeforeTheStopMark(t)
		pool := st.Pool()
		var marked bool
		if err := pool.QueryRow(t.Context(), `select exists (select 1 from information_schema.columns where table_name = 'issues' and column_name = 'stopped_by')`).
			Scan(&marked); err != nil || marked {
			t.Fatalf("premise: the schema of the release before has issues.stopped_by %t (%v), want no such column", marked, err)
		}
		for _, statement := range []string{
			`insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq, handed_over,
				repo, default_branch, github_repo)
				values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'in_progress', 'U', 1, true,
				'acme/widgets', 'main', 'acme/widgets')`,
			`insert into issues (key, tree, parent, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq,
				repo, default_branch, github_repo)
				values ('LEGION-209', 'LEGION-208', 'LEGION-208', 'LEGION', 'LEGION-209', 'verifying', 1, 'backlog', 'backlog', 'V', 2,
				'acme/widgets', 'main', 'acme/widgets')`,
			`insert into flow_runs (project, issue, began_at, began_by, ended_at, ended_by)
				values ('LEGION', 'LEGION-209', now() - interval '1 hour', 'admission', now(), 'backlog')`,
		} {
			if _, err := pool.Exec(t.Context(), statement); err != nil {
				t.Fatalf("write the park as the release before wrote it: %v", err)
			}
		}
		applyMigrationsByHand(t, st, later)
		if got := readIssue(t, pool, parkUpgradeChild); got == nil || !record.VerificationParked(*got) || got.StoppedBy != "" || parkResumeRuns(t, pool) != 0 {
			t.Fatalf("premise: the upgraded park reads %+v with %d resumed runs, want its verification parked, no stop recorded and none resumed",
				got, parkResumeRuns(t, pool))
		}
		engine := parkUpgradeEngine()
		parkUpgradePersonMoves(t, pool, engine, 3, "in_progress")
		if got := parkResumeRuns(t, pool); got != 1 {
			t.Fatalf("a person's in_progress of the park the release before wrote opened %d resumed runs of %s, want 1", got, parkUpgradeChild)
		}
	})
	t.Run("the park a current controller stop holds", func(t *testing.T) {
		t.Parallel()
		pool, records := isolatedOutboxPool(t), record.NewStore()
		root := parkUpgradeRoot
		putOutboxIssue(t, pool, records, record.Issue{Key: parkUpgradeRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: parkUpgradeRoot, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 1})
		putOutboxIssue(t, pool, records, record.Issue{Key: parkUpgradeChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: parkUpgradeRoot, Parent: &root, Title: parkUpgradeChild, Phase: phase.Verifying, Generation: 1, Status: "testing",
			DispatchStatus: "testing", Rank: "V", LastDispatchSeq: 1})
		board := &nativeStopBoard{events: make(map[int64]json.RawMessage)}
		queue := nativeStopQueue(t, pool, records, board, parkUpgradeEngine())
		parkUpgradeNativeMove(t, queue, board, 2, dispatch.Actor{Kind: "session", ID: "ses-controller"}, "backlog", string(claim.RoleController))
		if got := readIssue(t, pool, parkUpgradeChild); got == nil || !record.VerificationParked(*got) || got.StoppedBy != parkUpgradeChild || parkResumeRuns(t, pool) != 0 {
			t.Fatalf("premise: the controller's park reads %+v with %d resumed runs, want its verification parked, stopped by itself and none resumed",
				got, parkResumeRuns(t, pool))
		}
		person := dispatch.Actor{Kind: "user", ID: "smoke"}
		parkUpgradeNativeMove(t, queue, board, 3, person, "in_progress", "")
		if got := readIssue(t, pool, parkUpgradeChild); got.StoppedBy != parkUpgradeChild || parkResumeRuns(t, pool) != 0 {
			t.Fatalf("a person's in_progress of the stopped park left %s stopped by %q with %d resumed runs, want the stop held and none resumed",
				parkUpgradeChild, got.StoppedBy, parkResumeRuns(t, pool))
		}
		parkUpgradeNativeMove(t, queue, board, 4, person, "todo", "")
		if got := readIssue(t, pool, parkUpgradeChild); got.StoppedBy != "" || parkResumeRuns(t, pool) != 1 {
			t.Fatalf("the person's todo left %s stopped by %q with %d resumed runs, want the stop cleared and one resumed run",
				parkUpgradeChild, got.StoppedBy, parkResumeRuns(t, pool))
		}
	})
}

func storeBeforeTheStopMark(t *testing.T) (*store.Store, []migrations.Migration) {
	t.Helper()
	st, err := testpg.OpenStore(t.Context(), testdb.Database(t, "legion_park_upgrade"))
	if err != nil {
		t.Fatalf("open the store of the release before: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == firstStopMarkMigration })
	if at < 1 {
		t.Fatalf("no embedded migration has version %d after the schema before it", firstStopMarkMigration)
	}
	applyMigrationsByHand(t, st, all[:at])
	return st, all[at:]
}

// firstStopMarkMigration is the earliest migration that adds issues.stopped_by; the release before
// the stop mark predates it.
const firstStopMarkMigration = 20261228153503

func parkUpgradeEngine() *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: "legion", Steps: config.DesignGateRootIssues.Steps(),
		ProductionCheckRole: claim.RoleImplementer}, quietLogger(), workflowtest.Core)
}

func parkUpgradeApply(t *testing.T, pool *store.Pool, engine *workflow.Engine, id string, fact intake.DispatchIssue) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", id, fact, engine); err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
}

func parkUpgradePersonMoves(t *testing.T, pool *store.Pool, engine *workflow.Engine, seq int64, status string) {
	t.Helper()
	parkUpgradeApply(t, pool, engine, fmt.Sprintf("person-%s-%d", status, seq), intake.DispatchIssue{Key: parkUpgradeChild, Seq: seq, Type: "issue.updated",
		Status: status, Title: parkUpgradeChild, Parent: parkUpgradeRoot, Rank: "V", PersonActor: "smoke", StatusChanged: true})
}

func parkUpgradeNativeMove(t *testing.T, queue *taskIssueQueue, board *nativeStopBoard, seq int64, actor dispatch.Actor, status, statusRole string) {
	t.Helper()
	fields := map[string]any{"parent": parkUpgradeRoot, "rank": "V", "labels": []string{}}
	if statusRole != "" {
		fields["status_role"] = statusRole
	}
	board.events[1000+seq] = nativeStatusMove(parkUpgradeChild, seq, actor, status, fields)
	snapshot := dispatch.WorkflowSnapshot{Issue: parkUpgradeChild, Project: "LEGION", Open: true, Status: status, Revision: seq,
		Parent: &dispatch.WorkflowTaskReference{Issue: parkUpgradeRoot, TaskKey: "default/child"}}
	if _, err := queue.applyLifecycle(t.Context(), snapshot, nativeLifecycleHint(parkUpgradeChild, seq), board.IssueEvent); err != nil {
		t.Fatalf("the issue worker's apply of %s's move to %s at %d: %v", parkUpgradeChild, status, seq, err)
	}
}

func parkResumeRuns(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var runs int
	if err := pool.QueryRow(t.Context(), `select count(*) from flow_runs where project = 'LEGION' and issue = $1 and began_by = 'resume' and ended_at is null`,
		parkUpgradeChild).Scan(&runs); err != nil {
		t.Fatalf("count the resumed runs of %s: %v", parkUpgradeChild, err)
	}
	return runs
}
