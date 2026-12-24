package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheArchitectSweepTickSendsARootArchitectTheWorkOfItsEntry(t *testing.T) {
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
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, root); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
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
		t.Fatalf("the start rows of %s before the sweep = %+v, want none: the row's own premise", root.Key, starts)
	}
	ticks := make(chan time.Time)
	w := &workflowRuntime{
		pool: pool, records: tickRecords(), dispatchProject: sweepProject, bootID: "test-boot", log: log, entrySweepTicks: ticks,
	}
	engine := workflow.New(records, workflow.Config{Project: sweepProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, w.workflowCore)
	admission := admit.New(records, engine, 1, sweepProject, log)
	w.engine, w.admission, w.handlers = engine, admission, []intake.Handler{engine, admission}
	swept := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*) from processed_events
			where event_id like 'entry-sweep:ARCHSWEEP:test-boot:%'`).Scan(&n); err != nil {
			t.Fatalf("read the sweeps applied: %v", err)
		}
		return n
	}

	sweeping, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { w.tickEntrySweep(pg.Worker(sweeping, pg.ClassSupervise)); close(done) }()
	period, at := entrySweepPeriod(0), time.Now()
	tick := func() {
		t.Helper()
		at = at.Add(period)
		taken := make(chan struct{})
		go func(at time.Time) {
			ticks <- at
			close(taken)
		}(at)
		testwait.Receive(t, "the entry sweep to take its tick", taken)
	}
	tick()
	testwait.Eventually(t, "the sweep to send the architect its entry's work", func() bool { return len(sweptStarts(t, pool, root.Key)) == 1 })
	first := sweptStarts(t, pool, root.Key)[0]
	if owed, err := w.owesEntryWork(pg.Worker(ctx, pg.ClassSupervise)); err != nil || owed {
		t.Fatalf("the sweep's gate over %s with its start queued answers owed = %t, %v; want nothing owed: a start already on its way is not owed twice",
			root.Key, owed, err)
	}
	for range 20 + 1 {
		tick()
	}
	stop()
	testwait.Receive(t, "the entry sweep to stop", done)
	if n := swept(); n != 1 {
		t.Fatalf("the runtime applied %d sweeps over twenty periods, want the one that sent the start: a sweep is applied only while something is owed", n)
	}

	want := sweptStart{id: first.id, role: claim.RoleArchitect,
		task:  workflow.ArchitectStartTask(workflow.ArchitectStart{Root: root, Gate: record.TreeGate{Steps: engine.GatedSteps()}}),
		entry: entry}
	if first != want {
		t.Fatalf("the start the sweep wrote for %s = %+v, want %+v: the sweep sends the architect the task the derivation gives over the record, at the entry its row names",
			root.Key, first, want)
	}
	if !strings.Contains(first.task, workflow.ArchitectFreshTreeLabel) {
		t.Fatalf("the task the sweep sent = %q, want the first-task instruction the derivation writes for a tree nobody has architected", first.task)
	}
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 1 || starts[0] != first {
		t.Fatalf("the start rows of %s after %d sweeps = %+v, want the one row %+v the first sweep wrote: a later sweep reads the start already on its way and writes nothing",
			root.Key, swept(), starts, first)
	}
}

func TestTheArchitectSweepWakesTheControllerForAStallInAQuietProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	registerProjectController(t, pool, quietStallProject)
	root := seedQuietArchitectStall(t, pool)

	engine := workflow.New(records, workflow.Config{Project: quietStallProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, quietStallProject, log)
	w := &workflowRuntime{
		pool: pool, records: tickRecords(), admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: quietStallProject, bootID: "test-boot", log: log,
	}
	swept := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*) from processed_events
			where event_id like 'entry-sweep:ARCHSTALL:test-boot:%'`).Scan(&n); err != nil {
			t.Fatalf("read the sweeps applied: %v", err)
		}
		return n
	}

	w.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now())
	if n := swept(); n != 1 {
		t.Fatalf("the sweep over a quiet project whose one root's architect took nothing applied %d facts, want the one that wakes the controller", n)
	}
	wakes := architectStalledWakes(t, pool, root.Key)
	if len(wakes) != 1 || !strings.HasPrefix(wakes[0], record.ArchitectTookNothing.Words()+":") {
		t.Fatalf("the architect-stalled wakes of %s = %q, want the one wake of the first arm", root.Key, wakes)
	}
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("the sweep wrote %s %+v, want no start: its architect holds the task of its entry, and the wake is what is left", root.Key, starts)
	}

	w.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now().Add(time.Second))
	if n := swept(); n != 1 {
		t.Fatalf("a second sweep after the wake applied %d facts in all, want still the one: the mark shuts the gate once the stall is told", n)
	}
	if wakes := architectStalledWakes(t, pool, root.Key); len(wakes) != 1 {
		t.Fatalf("the architect-stalled wakes of %s after a second sweep = %q, want the one", root.Key, wakes)
	}
}

func TestA2ArchitectStallDoesNotWakeTheLegacyController(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	pool := isolatedOutboxPool(t)
	registerProjectController(t, pool, quietStallProject)
	root := seedQuietArchitectStall(t, pool)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{
			IssueKey: root.Key, Project: quietStallProject, Status: root.Status,
			Mode: "a2", ModeEpoch: 1, RunEpoch: 1, Revision: 4, AppliedEventSeq: 4,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	log := quietLogger()
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: quietStallProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, quietStallProject, log)
	w := &workflowRuntime{pool: pool, records: tickRecords(), admission: admission,
		handlers: []intake.Handler{engine, admission}, dispatchProject: quietStallProject, bootID: "test-boot", log: log}
	w.applyEntrySweep(ctx, w.clockNow())
	if wakes := architectStalledWakes(t, pool, root.Key); len(wakes) != 0 {
		t.Fatalf("an A2 architect's stall was sent to the legacy controller: %q", wakes)
	}
}

const quietStallProject = "ARCHSTALL"

func seedQuietArchitectStall(t *testing.T, pool *store.Pool) record.Issue {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	now := time.Now().UTC()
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
	queued := now.Add(-20 * time.Minute)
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

func TestTheArchitectSweepsStallArmsAreServedOnTheStateWhetherOrNotTheControllerWasTold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	root := seedQuietArchitectStall(t, pool)
	engine := workflow.New(records, workflow.Config{Project: quietStallProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, quietStallProject, log)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	project, err := claim.ProjectToken(quietStallProject)
	if err != nil {
		t.Fatal(err)
	}
	view := &source{
		store: st, records: records, project: quietStallProject, projectToken: project, runtime: "tmux", admissionCap: 1,
		startedAt: time.Now(), deployment: func([]sandbox.CacheStatus) capabilities.Deployment { return capabilities.Deployment{} },
		reports:         func() map[claim.Token]capabilities.Report { return nil },
		architectStalls: admission,
	}
	served := func() []record.ArchitectStallArm {
		t.Helper()
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("begin the state snapshot: %v", err)
		}
		defer tx.Rollback(ctx)
		state, _, err := view.State(ctx, tx)
		if err != nil {
			t.Fatalf("State: %v", err)
		}
		issue, shown := state.Issues[root.Key]
		if !shown {
			t.Fatalf("the state carries no view of %s", root.Key)
		}
		return issue.ArchitectStalls
	}
	tookNothing := []record.ArchitectStallArm{record.ArchitectTookNothing}

	if arms := served(); !slices.Equal(arms, tookNothing) {
		t.Fatalf("the state serves %s the arms %v while no controller is registered, want %v: the arm holds whether or not "+
			"anybody was told of it", root.Key, arms, tookNothing)
	}

	registerProjectController(t, pool, quietStallProject)
	if arms := served(); !slices.Equal(arms, tookNothing) {
		t.Fatalf("the state serves %s the arms %v once a controller is registered, want %v", root.Key, arms, tookNothing)
	}
	if wakes := architectStalledWakes(t, pool, root.Key); len(wakes) != 0 {
		t.Fatalf("the architect-stalled wakes of %s = %q, want none: the state's reading sends nothing", root.Key, wakes)
	}
	w := &workflowRuntime{
		pool: pool, records: tickRecords(), admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: quietStallProject, bootID: "test-boot", log: log,
	}
	w.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now())
	if wakes := architectStalledWakes(t, pool, root.Key); len(wakes) != 1 {
		t.Fatalf("the architect-stalled wakes of %s after the sweep = %q, want the one that tells the registered controller", root.Key, wakes)
	}
	if arms := served(); !slices.Equal(arms, tookNothing) {
		t.Fatalf("the state serves %s the arms %v after the controller was told, want %v: a told arm still holds", root.Key, arms, tookNothing)
	}
}

func TestEntrySweepExpiresTechnicalReviewWithoutOtherWork(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	log := quietLogger()
	const project = "ARCHSWEEP"
	const key = "ARCHSWEEP-901"
	issue := record.Issue{Key: key, Tree: key, Project: project, Title: "the review",
		Phase: phase.Reviewing, Status: "needs_review", Generation: 1, HandedOver: true,
		Rank: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: issue.Repo,
			Number: 91, Branch: claim.IssueBranch(key), HeadSHA: "head-91", ConflictingHead: "head-91", State: record.PullRequestOpen}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer,
			CompletedAt: time.Now().Add(-time.Hour), HandoffCommit: "head-91", HandoffRecord: "review-91", HandoffVersion: 1,
			Decision: &record.ReviewDecision{DeferredStuck: &record.DeferredReviewStuck{
				Repo: issue.Repo, Number: 91, Head: "head-91", HandoffRecord: "review-91", HandoffVersion: 1,
			}}})
	}); err != nil {
		t.Fatalf("seed the overdue technical review: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, project, log)
	w := &workflowRuntime{pool: pool, records: records, admission: admission,
		handlers: []intake.Handler{engine, admission}, dispatchProject: project, bootID: "test-boot", log: log}
	at := time.Now()
	w.applyEntrySweep(ctx, at)
	w.applyEntrySweep(ctx, at.Add(time.Second))
	var notices int
	if err := pool.QueryRow(ctx, `select count(*) from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = 'review-stuck'`, key).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Fatalf("review-stuck notices after two idle sweeps = %d, want one", notices)
	}
}
