package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAFactsPassSendsAMissingRootArchitectTheWorkOfItsEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	const sweepProject = "ARCHSWEEP"
	root := record.Issue{Key: "ARCHSWEEP-900", Tree: "ARCHSWEEP-900", Project: sweepProject, Title: "the root",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "ARCHSWEEP-900", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	project, err := claim.ProjectToken(sweepProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	const entry = 2
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, root); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, sweepProject, root.Key); err != nil {
			return err
		}
		stored := workflow.ArchitectStartTask(workflow.ArchitectStart{
			Root: record.Issue{Key: root.Key, Tree: root.Key, Phase: phase.Admitted, Generation: 99}})
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: claim.RoleArchitect, Claim: token,
			Entry: entry, EntryTask: stored, EntryRaisedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("seed the root whose architect is behind its entry: %v", err)
	}
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("the start rows of %s before the pass = %+v, want none: the row's own premise", root.Key, starts)
	}
	engine := workflow.New(records, workflow.Config{Project: sweepProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, sweepProject, log)

	applyFactPass(t, pool, root.Key, "first-pass", engine, admission)
	starts := sweptStarts(t, pool, root.Key)
	if len(starts) != 1 {
		t.Fatalf("the start rows of %s after a fact's pass = %+v, want the one start of the work of its entry: its architect has no claim",
			root.Key, starts)
	}
	first := starts[0]
	for i := range 3 {
		applyFactPass(t, pool, root.Key, fmt.Sprintf("later-pass-%d", i), engine, admission)
	}

	want := sweptStart{id: first.id, role: claim.RoleArchitect,
		task:  workflow.ArchitectStartTask(workflow.ArchitectStart{Root: root, Gate: record.TreeGate{Steps: engine.GatedSteps()}}),
		entry: entry}
	if first != want {
		t.Fatalf("the start the pass wrote for %s = %+v, want %+v: the pass sends the architect the task the derivation gives over the record, at the entry its row names",
			root.Key, first, want)
	}
	if !strings.Contains(first.task, workflow.ArchitectFreshTreeLabel) {
		t.Fatalf("the task the pass sent = %q, want the first-task instruction the derivation writes for a tree nobody has architected", first.task)
	}
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 1 || starts[0] != first {
		t.Fatalf("the start rows of %s after three more passes = %+v, want the one row %+v the first pass wrote: a later pass reads the start already on its way and writes nothing",
			root.Key, starts, first)
	}
}

func TestAnArchitectThatSaysReadyIsSentTheWorkOfItsEntryWithNoPassAndNoTimer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	const readyProject = "ARCHREADY"
	root := record.Issue{Key: "ARCHREADY-900", Tree: "ARCHREADY-900", Project: readyProject, Title: "the root",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "ARCHREADY-900", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	project, err := claim.ProjectToken(readyProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	const entry = 2
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, root); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, readyProject, root.Key); err != nil {
			return err
		}
		stored := workflow.ArchitectStartTask(workflow.ArchitectStart{
			Root: record.Issue{Key: root.Key, Tree: root.Key, Phase: phase.Admitted, Generation: 99}})
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: claim.RoleArchitect, Claim: token,
			Entry: entry, EntryTask: stored, EntryRaisedAt: time.Now().UTC()}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry)
			values ($1, $2, $3, $3, 'architect', 1, 'ses', '/sessions/ses.jsonl', 'ready', 1, 0, 0, 0, 0, 0)`,
			string(token), project, root.Key)
		return err
	}); err != nil {
		t.Fatalf("seed the root whose ready architect is behind its entry: %v", err)
	}
	engine := readyArchitectEngine(records, readyProject, log)
	admission := admit.New(records, engine, 1, readyProject, log)
	applyFactPass(t, pool, root.Key, "pass-before-the-ready", engine, admission)
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("a fact's pass over %s wrote %+v, want no start: a pass starts only a missing agent, the test's own premise", root.Key, starts)
	}
	sup, _ := newOutboxSupervisor(t, strings.ToLower(readyProject), t.TempDir())
	runner := &outbox{log: log, pool: pool, dispatchProject: readyProject, records: records, supervisor: sup, project: strings.ToLower(readyProject),
		now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	w := &workflowRuntime{pool: pool, engine: engine, log: log, outbox: runner, readied: newWakeSet[claim.Token]()}
	sending, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { w.releaseReadied(pg.Worker(sending, pg.ClassSupervise)); close(done) }()
	defer func() {
		stop()
		testwait.Receive(t, "the ready architects' loop to stop", done)
	}()

	w.claimReady(supervise.Claim{Token: token, Project: project, Issue: root.Key, Tree: root.Key, Role: claim.RoleArchitect,
		State: supervise.StateReady})
	testwait.Eventually(t, "the architect's ready to send it the work of its entry with no pass and no timer", func() bool {
		return len(sweptStarts(t, pool, root.Key)) == 1
	})
	if start := sweptStarts(t, pool, root.Key)[0]; start.role != claim.RoleArchitect || start.entry != entry {
		t.Fatalf("the start the ready wrote = %+v, want the architect's start of entry %d", start, entry)
	}
}

func readyArchitectEngine(records record.Store, project string, log *slog.Logger) *workflow.Engine {
	return workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
}

func TestTheArchitectSweepDoesNotRunForAnUntakenTaskAlone(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	root := seedQuietArchitectStall(t, pool, time.Now().UTC().Add(-20*time.Minute))

	engine := workflow.New(records, workflow.Config{Project: quietStallProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, quietStallProject, log)

	applyFactPass(t, pool, root.Key, "first-pass", engine, admission)
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("the pass wrote %s %+v, want no start: its architect already holds the task of its entry", root.Key, starts)
	}

	applyFactPass(t, pool, root.Key, "second-pass", engine, admission)
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("the second pass wrote %s %+v, want no start: its architect already holds the task of its entry", root.Key, starts)
	}
}

const quietStallProject = "ARCHSTALL"

func seedQuietArchitectStall(t *testing.T, pool *store.Pool, queued time.Time) record.Issue {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	root := record.Issue{Key: "ARCHSTALL-910", Tree: "ARCHSTALL-910", Project: quietStallProject, Title: "the root",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "ARCHSTALL-910", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	project, err := claim.ProjectToken(quietStallProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	const entry = 2
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, root); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: queued}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: claim.RoleArchitect, Claim: token,
			Entry: entry, EntryTask: "Take the tree up.", EntryRaisedAt: queued}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry)
			values ($1, $2, $3, $3, 'architect', 1, 'ses', '/sessions/ses.jsonl', 'idle', 1, 0, 0, 0, 0, $4)`,
			string(token), project, root.Key, int64(entry)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, entry)
			values ($1, 'outbox:31', 'Take the tree up.', $2, 1, '', $3)`, string(token), queued, int64(entry))
		return err
	}); err != nil {
		t.Fatalf("seed the root whose architect took nothing: %v", err)
	}
	return root
}
