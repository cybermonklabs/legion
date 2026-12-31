package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func stepWrites(t *testing.T, pool *pgxpool.Pool, issue string) []record.StepRecord {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindStepRecord), issue)
	if err != nil {
		t.Fatalf("read the step records of %s: %v", issue, err)
	}
	defer rows.Close()
	var got []record.StepRecord
	for rows.Next() {
		var write record.StepRecord
		if err := rows.Scan(&write); err != nil {
			t.Fatalf("decode a step record of %s: %v", issue, err)
		}
		got = append(got, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the step records of %s: %v", issue, err)
	}
	return got
}

type stepRun struct {
	end        string
	task       string
	kind       string
	step       int
	generation uint64
	starts     int64
}

func start(kind string, step int, generation uint64, starts int64) stepRun {
	return stepRun{task: "default", kind: kind, step: step, generation: generation, starts: starts}
}

func end(result, kind string, step int, generation uint64, starts int64) stepRun {
	return stepRun{end: result, task: "default", kind: kind, step: step, generation: generation, starts: starts}
}

func (r stepRun) of(task string) stepRun {
	r.task = task
	return r
}

func assertStepWrites(t *testing.T, pool *pgxpool.Pool, key string, want ...stepRun) {
	t.Helper()
	got := stepWrites(t, pool, key)
	var lines []string
	for _, w := range got {
		result := ""
		if w.Result != nil {
			result = *w.Result
		}
		lines = append(lines, fmt.Sprintf("%s %s/%d generation %d ended %t result %q", w.ID, w.Kind, w.Step, w.Generation, w.EndedAt != nil, result))
	}
	fail := func(why string) {
		t.Helper()
		t.Fatalf("%s: the step records of %s are\n\t%s\nwant %+v", why, key, strings.Join(lines, "\n\t"), want)
	}
	if len(got) != len(want) {
		fail(fmt.Sprintf("%d rows, want %d", len(got), len(want)))
	}
	for i, w := range want {
		g := got[i]
		result := ""
		if g.Result != nil {
			result = *g.Result
		}
		if g.ID != workflow.StepID(key, w.generation, record.StepPlace{Task: w.task, Kind: w.kind, Place: w.step}, w.starts) || g.Task != w.task || g.Kind != w.kind || g.Step != w.step ||
			g.Generation != w.generation || (g.EndedAt != nil) != (w.end != "") || result != w.end {
			fail(fmt.Sprintf("row %d is not %+v", i, w))
		}
	}
}

func closeFinishingTree(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
	t.Helper()
	apply(t, pool, admission, "root-parked", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
}

func reopenFinishingTree(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
	t.Helper()
	confirmNeverMerged(t, pool, finishedRoot)
	apply(t, pool, admission, "root-reopened", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
}

func handOverAtTheLingersEnd(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler, key string) {
	t.Helper()
	expireLinger(t, pool, admission, engine)
	apply(t, pool, admission, key+"-handed-over", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: key, Parent: finishedRoot, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	if got := issue(t, pool, key); got.Tree != key || got.Generation != 2 {
		t.Fatalf("the handed-over %s = %#v, want a root of its own at generation 2", key, got)
	}
}

func seedAwaitingPullRequest(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{Issue: awaiting, Repo: "acme/widgets", Number: 5,
			Branch: "legion/LEGION-5", HeadSHA: "head-5", Generation: 1, State: record.PullRequestOpen}); err != nil {
			t.Fatalf("seed the pull request of %s: %v", awaiting, err)
		}
	})
}

// takeMergeAsTheDaemon takes the merge of key's pull request as the daemon's workflow core does: the
// core's take_merge effect runs workflow Engine.TakeMerge (workflowcore Core.takeMerge), and the same
// apply then settles the fact in that transaction (corerun Runner.apply calls Core.SettleFact, which
// calls Engine.SettleFact). The settle ends the open run of the merge step and writes its record;
// takeMergeOf alone stops before it.
func takeMergeAsTheDaemon(t *testing.T, pool *pgxpool.Pool, engine *workflow.Engine, key string, number int, mergeSHA string) {
	t.Helper()
	recordMerged(t, pool, number, mergeSHA)
	inEngineFact(t, pool, engine, fmt.Sprintf("take the merge of #%d for %s", number, key), key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if err := engine.TakeMerge(ctx, tx, issue, "default", "acme/widgets", number, true); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	})
}

func TestAHandedOverMemberWhoseLingerEndedItsStepGetsNoSecondEnd(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	closeFinishingTree(t, pool, admission, engine)
	assertStepWrites(t, pool, heldTesting, end("stopped", "step", 3, 1, 1))
	handOverAtTheLingersEnd(t, pool, admission, engine, heldTesting)
}

func TestALingeringMemberThatNeverMergesEndsItsMergeStepOnce(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	closeFinishingTree(t, pool, admission, engine)
	assertStepWrites(t, pool, awaiting)
	handOverAtTheLingersEnd(t, pool, admission, engine, awaiting)
}

func TestAReadmittedTreeEndsTheOpenMergeStepBeforeItStartsTheMemberAgain(t *testing.T) {
	t.Parallel()
	t.Run("the promotion", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		seedAwaitingPullRequest(t, pool)
		closeFinishingTree(t, pool, admission, engine)
		assertStepWrites(t, pool, awaiting)
		reopenFinishingTree(t, pool, admission, engine)
	})
	t.Run("the merge before the promotion", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		seedAwaitingPullRequest(t, pool)
		closeFinishingTree(t, pool, admission, engine)
		for _, key := range []string{"LEGION-50", "LEGION-51", "LEGION-52"} {
			seedSlotted(t, pool, key, "Z")
		}
		reopenFinishingTree(t, pool, admission, engine)
		if architectStarts(t, pool, finishedRoot) != 0 {
			t.Fatalf("the reopened root was promoted with every slot taken")
		}
		recordMerged(t, pool, 5, "merge-5")
		shown := issue(t, pool, awaiting).DispatchStatus
		flow := engine.(*workflow.Engine)
		if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "ask the close of a delivered issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if err := flow.DeliverRunAtMerge(ctx, tx, awaiting, []record.PullRequest{{Repo: "acme/widgets", Number: 5}}); err != nil {
				return err
			}
			return flow.CloseDelivered(ctx, tx, awaiting, shown)
		}); err != nil {
			t.Fatalf("the finalized merge's reload of %s: %v", awaiting, err)
		}
		t.Logf("DIAG after the finalized merge's reload: %s at %s, step records %+v", awaiting, issue(t, pool, awaiting).Phase, stepWrites(t, pool, awaiting))
		apply(t, pool, admission, "slot-freed", intake.DispatchIssue{Key: "LEGION-50", ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "backlog", Title: "LEGION-50", Rank: "Z", HandedOver: true}, engine)
		if architectStarts(t, pool, finishedRoot) != 1 {
			t.Fatalf("the reopened root was not promoted once a slot was free")
		}
		t.Logf("DIAG after the promotion: %s at %s, step records %+v", awaiting, issue(t, pool, awaiting).Phase, stepWrites(t, pool, awaiting))
		assertStepWrites(t, pool, awaiting, end("passed", "merge", 0, 1, 1))
	})
	t.Run("a hand-over of a member held from merging", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		seedAwaitingPullRequest(t, pool)
		held := issue(t, pool, awaiting)
		held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Merging, Reason: record.HoldEscalated}
		putIssue(t, pool, held)
		closeFinishingTree(t, pool, admission, engine)
		handOverAtTheLingersEnd(t, pool, admission, engine, awaiting)
		if got := issue(t, pool, awaiting); got.Generation != 2 {
			t.Fatalf("the handed-over member stands at generation %d, want 2", got.Generation)
		}
		recordMerged(t, pool, 5, "merge-5")
	})
}

func TestAHandedOverIssueEndsItsOldRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "finished root", Tree: "LEGION-208", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", LastDispatchSeq: 1}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "testing child", Tree: root.Key, Parent: &parent,
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "B", LastDispatchSeq: 1}
	putIssue(t, pool, root)
	putIssue(t, pool, child)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: child.Key, Repo: "acme/widgets", Number: 42,
			Branch: "legion/LEGION-209", HeadSHA: "head-42", State: record.PullRequestOpen}); err != nil {
			t.Fatalf("seed open pull request: %v", err)
		}
		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open old tree lifecycle: %v", err)
		}
		lifecycle, err := treelifecycle.ReserveCleanup(testpg.Held(t, ctx), tx, "legion", root.Key, treelifecycle.AuthorityWorkflow)
		if err != nil {
			t.Fatalf("reserve old tree cleanup: %v", err)
		}
		if err := treelifecycle.ConfirmCleanup(testpg.Held(t, ctx), tx, "legion", root.Key, lifecycle.Epoch); err != nil {
			t.Fatalf("confirm old tree cleanup: %v", err)
		}
	})

	apply(t, pool, admission, "person-hands-over", intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", StatusChanged: true, Title: child.Title, Parent: root.Key, Rank: child.Rank, HandedOver: handed}, engine)

	if got := issue(t, pool, child.Key); got.Tree != child.Key || got.Generation != 2 || got.Phase != phase.Testing {
		t.Fatalf("handed-over child = %#v, want its own tree at generation 2 in testing", got)
	}
}
