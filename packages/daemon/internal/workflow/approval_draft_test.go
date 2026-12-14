package workflow

import (
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// approvalEngine is the workflow engine of a project that requires a person's approval of steps
// before any implementation step of a tree starts.
func approvalEngine(steps []record.DesignStep) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: steps, ReviewRoundCap: 3, Linger: time.Hour, ReviewAppLogin: testReviewApp,
		Repositories: testRepositories, Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, nil)
}

// approvalReviewer is the person whose reviews these tests apply.
var approvalReviewer = dispatch.Actor{Kind: "user", ID: "alice"}

// seedApproval writes the cache row of key's document of step, artifact, approved at approved.
func seedApproval(t *testing.T, pool *pgxpool.Pool, key string, step record.DesignStep, artifact string, approved int) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutApproval(t.Context(), tx, record.DesignApproval{Issue: key, Step: step, ArtifactID: artifact,
			ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 5}})
	})
}

// A new draft of the root's spec, and a person's changes request on that draft, arrive while the
// tree works: the root's task implements, and its child's task stands at its merge with its pull
// request queued. The approved version stands (R37: a draft replaces no approved version), so
// nothing moves: both tasks stay where they stand, no worker is suspended or told anything, no
// merge-queue removal or design news is queued, and only the root's architect hears the changes
// request.
func TestARootSpecDraftDuringWorkStopsNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := approvalEngine([]record.DesignStep{record.DesignStepSpec})
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)})
	// A plan has one task that merges (plan.Supported refuses a second task no task needs), and
	// that task reaches its merge only after every task it needs is done, so the merge beside the
	// root's implementation is a child's.
	child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {
		seedTasks(t, pool, "LEGION-209", 3, planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
	})
	seedChildPR(t, pool, record.PullRequestOpen)
	const spec = "spec-208"
	seedApproval(t, pool, root.Key, record.DesignStepSpec, spec, 3)
	keys := []string{root.Key, child.Key}
	before := map[string]map[string]record.PlanTask{}
	outboxBefore := map[string]int{}
	for _, key := range keys {
		before[key] = tasksOf(t, pool, engine, key)
		outboxBefore[key] = outboxRowsOf(t, pool, key)
	}

	applyMirrored(t, pool, engine, "spec-version-4", intake.DispatchArtifact{
		Key: root.Key, ArtifactID: spec, Kind: intake.DispatchArtifactVersion, Version: 4, Mark: record.EventMark{Seq: 6}})
	applyMirrored(t, pool, engine, "spec-changes-4", intake.DispatchArtifact{
		Key: root.Key, ArtifactID: spec, Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "tighten R2",
		Mark: record.EventMark{Seq: 7}, Actor: approvalReviewer})

	for _, key := range keys {
		if after := tasksOf(t, pool, engine, key); !maps.EqualFunc(before[key], after, sameTaskStanding) {
			t.Fatalf("the tasks of %s after a draft and its changes request = %+v, want them where they stood: %+v", key, after, before[key])
		}
	}
	for key, want := range map[string]phase.Phase{root.Key: phase.Implementing, child.Key: phase.Merging} {
		if got := phaseOf(t, pool, key); got != want {
			t.Fatalf("%s = %s after a draft, want %s", key, got, want)
		}
	}
	for _, key := range keys {
		for _, op := range []string{"suspend", "start", "resume"} {
			if rows := superviseRowsOf(t, pool, key, op); len(rows) != 0 {
				t.Fatalf("a draft wrote the %s rows %+v of %s, want none", op, rows, key)
			}
		}
		for _, kind := range []record.OutboxKind{record.OutboxKindMergeQueueRemoval, record.OutboxKindDesignChanges, record.OutboxKindApprovalSeed} {
			if rows := issueOutboxOf(t, pool, key, string(kind)); len(rows) != 0 {
				t.Fatalf("a draft queued %d %s rows of %s, want none", len(rows), kind, key)
			}
		}
	}
	changes := noticesOf(t, pool, root.Key, "design-changes-requested")
	if len(changes) != 1 || changes[0].Role != claim.RoleArchitect {
		t.Fatalf("the changes-request notices = %+v, want one, to the root's architect", changes)
	}
	if rows := outboxRowsOf(t, pool, root.Key); rows != outboxBefore[root.Key]+1 {
		t.Fatalf("the outbox holds %d rows of the root after the draft, want the %d it held and the architect's notice", rows, outboxBefore[root.Key])
	}
	if rows := outboxRowsOf(t, pool, child.Key); rows != outboxBefore[child.Key] {
		t.Fatalf("the outbox holds %d rows of %s after the draft, want the %d it held", rows, child.Key, outboxBefore[child.Key])
	}
	approvals := approvalsOf(t, pool, root.Key)
	if got := approvals[record.DesignStepSpec]; got.ApprovedVersion == nil || *got.ApprovedVersion != 3 {
		t.Fatalf("the spec's cache row after a draft = %+v, want version 3 approved still", got)
	}
}

// sameTaskStanding says two records of one task stand alike: same state, same place, same wait.
func sameTaskStanding(a, b record.PlanTask) bool {
	return a.State == b.State && a.Place == b.Place && a.StepWait == b.StepWait
}

// approvalsOf is the cache rows of key's design documents, by step.
func approvalsOf(t *testing.T, pool *pgxpool.Pool, key string) map[record.DesignStep]record.DesignApproval {
	t.Helper()
	var rows map[record.DesignStep]record.DesignApproval
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().ApprovalsOf(t.Context(), tx, key)
		return err
	})
	return rows
}
