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
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func TestAnArchitectThatSaysReadyIsSentTheWorkOfItsEntryBeforeTheNextSweepTick(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	const sweepProject = "ARCHREADY"
	root := record.Issue{Key: "ARCHREADY-900", Tree: "ARCHREADY-900", Project: sweepProject, Title: "the root",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "ARCHREADY-900", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	project, err := claim.ProjectToken(sweepProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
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
			Entry: 2, EntryTask: stored, EntryRaisedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("seed the root whose architect is behind its entry: %v", err)
	}
	w := &workflowRuntime{
		pool: pool, records: tickRecords(), dispatchProject: sweepProject, bootID: "test-boot", log: log,
		entrySweepTicks: make(chan time.Time), entryWake: make(chan struct{}, 1), readied: newWakeSet[claim.Token](),
	}
	engine := workflow.New(records, workflow.Config{Project: sweepProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, w.workflowCore)
	admission := admit.New(records, engine, 1, sweepProject, log)
	w.engine, w.admission, w.handlers = engine, admission, []intake.Handler{engine, admission}
	if owed, err := w.owesEntryWork(pg.Worker(ctx, pg.ClassSupervise)); err != nil || !owed {
		t.Fatalf("the sweep's gate over %s answers owed = %t, %v; want the entry's work owed: the test's own premise", root.Key, owed, err)
	}
	sweeping, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { w.tickEntrySweep(pg.Worker(sweeping, pg.ClassSupervise)); close(done) }()
	defer func() {
		stop()
		testwait.Receive(t, "the entry sweep to stop", done)
	}()
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("the start rows of %s before the ready = %+v, want none: the test's own premise", root.Key, starts)
	}

	w.claimReady(supervise.Claim{Token: token, Project: project, Issue: root.Key, Tree: root.Key, Role: claim.RoleArchitect,
		State: supervise.StateReady})
	testwait.Eventually(t, "the architect's ready to send it the work of its entry with no sweep tick", func() bool {
		return len(sweptStarts(t, pool, root.Key)) == 1
	})
}

func TestTheArchitectSweepDoesNotRunForAnUntakenTaskAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	registerProjectController(t, pool, quietStallProject)
	root := seedQuietArchitectStall(t, pool, time.Now().UTC().Add(-20*time.Minute))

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
	if n := swept(); n != 0 {
		t.Fatalf("the sweep applied %d facts for an untaken task, want none", n)
	}
	if wakes := architectStalledWakes(t, pool, root.Key); len(wakes) != 0 {
		t.Fatalf("controller stall notices for %s = %q, want none", root.Key, wakes)
	}
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("the sweep wrote %s %+v, want no start: its architect already holds the task of its entry", root.Key, starts)
	}

	w.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now().Add(time.Second))
	if n := swept(); n != 0 {
		t.Fatalf("the second sweep brought the total to %d facts, want none", n)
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

func TestStateShowsAnArchitectStallWithoutAControllerNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	root := seedQuietArchitectStall(t, pool, time.Now().UTC().Add(-20*time.Minute))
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
	if wakes := architectStalledWakes(t, pool, root.Key); len(wakes) != 0 {
		t.Fatalf("the architect-stalled notices of %s after the sweep = %q, want none", root.Key, wakes)
	}
	if arms := served(); !slices.Equal(arms, tookNothing) {
		t.Fatalf("the state serves %s the arms %v after the sweep, want %v", root.Key, arms, tookNothing)
	}
}

func TestDesignGateOverdueReminderDelivery(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"same run", "gate registered", "root readmitted", "root left admitted", "root waits for a person"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			pool := isolatedOutboxPool(t)
			records, log := record.NewStore(), quietLogger()
			now := time.Now().UTC().Add(time.Minute)
			root := seedQuietArchitectStall(t, pool, now.Add(-workflow.ArchitectGateWake-5*time.Minute))
			engine := workflow.New(records, workflow.Config{Project: quietStallProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			admission := admit.New(records, engine, 1, quietStallProject, log)
			admission.UseClock(func() time.Time { return now })
			if _, err := intake.ApplyFact(ctx, pool, "entry-sweep", "overdue-design", intake.EntrySweep{}, engine, admission); err != nil {
				t.Fatalf("sweep the overdue root: %v", err)
			}

			project, err := claim.ProjectToken(quietStallProject)
			if err != nil {
				t.Fatal(err)
			}
			token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			topic := notify.RoleTopicPrefix + string(token)
			publisher := &holderPublisher{}
			publisher.setAbsent(topic)
			sup, _ := newOutboxSupervisor(t, project, t.TempDir())
			sup.store = outboxTreeStore(t, pool)
			runner := &outbox{pool: pool, records: records, notices: publisher, supervisor: sup,
				project: project, dispatchProject: quietStallProject, now: func() time.Time { return now }, log: log}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("drain without a role holder: %v", err)
			}
			var next time.Time
			var attempts int
			if err := pool.QueryRow(ctx, `select next_at, attempts from outbox
				where issue = $1 and kind = 'notice' and payload->>'kind' = 'design-gate-overdue'`, root.Key).Scan(&next, &attempts); err != nil {
				t.Fatalf("read the overdue reminder after its delivery wait: %v", err)
			}
			if tried, got := publisher.snapshot(); tried != 1 || len(got) != 0 || attempts != 1 || !next.After(now) {
				t.Fatalf("without a holder: %d publishes attempted, %d delivered, row tried %d times (retry after drain: %t); want one waiting attempt",
					tried, len(got), attempts, next.After(now))
			}

			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				switch scenario {
				case "gate registered":
					return records.PutGate(ctx, tx, record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: "spec", LatestVersion: 1})
				case "root readmitted":
					_, err := tx.Exec(ctx, `update issues set generation = generation + 1, tree_generation = generation + 1 where key = $1`, root.Key)
					return err
				case "root left admitted":
					_, err := recordtest.SeedAt(ctx, tx, records, root, phase.Planning)
					return err
				case "root waits for a person":
					waiting := root
					waiting.Awaiting = &record.Awaiting{Ask: "wait-ask", Since: record.EventMark{Seq: 1, At: now}}
					_, err := recordtest.SeedAt(ctx, tx, records, waiting, phase.AwaitingPerson)
					return err
				}
				return nil
			}); err != nil {
				t.Fatalf("change the root while the reminder waits: %v", err)
			}
			publisher.setAbsent()
			publisher.holdBy(func() string { return "ses" })
			now = next.Add(time.Second)
			if scenario == "root waits for a person" {
				drainDesignGateReminderBehindBarrier(t, ctx, runner, root)
			} else if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("drain after the architect acquired its role: %v", err)
			}
			tried, got := publisher.snapshot()
			if scenario == "same run" {
				if tried != 2 || len(got) != 1 || got[0].topic != topic || got[0].holder != "ses" ||
					got[0].message != "design-gate-overdue on "+root.Key {
					t.Fatalf("delivery = %+v (%d publish attempts), want the reminder delivered once to %s's session ses", got, tried, topic)
				}
			} else if tried != 1 || len(got) != 0 {
				t.Fatalf("published obsolete reminder after %s: %+v (%d publish attempts, want only the initial wait)", scenario, got, tried)
			}
			var waiting bool
			if err := pool.QueryRow(ctx, `select exists (select from outbox
				where issue = $1 and kind = 'notice' and payload->>'kind' = 'design-gate-overdue')`, root.Key).Scan(&waiting); err != nil || waiting {
				t.Fatalf("overdue reminder still queued after the retry = %t, err = %v; want the row finished", waiting, err)
			}
			if scenario != "root waits for a person" {
				return
			}

			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				resumed, err := recordtest.SeedAt(ctx, tx, records, root, phase.Admitted)
				if err != nil {
					return err
				}
				if resumed.TreeRun() != root.TreeRun() {
					t.Fatalf("resume changed the tree run from %d to %d", root.TreeRun(), resumed.TreeRun())
				}
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: claim.RoleArchitect, Claim: token,
					Entry: 3, EntryTask: "Read the person's answer.", EntryRaisedAt: now})
			}); err != nil {
				t.Fatalf("resume the root: %v", err)
			}
			sweepAndDrain := func(id string) {
				t.Helper()
				if _, err := intake.ApplyFact(ctx, pool, "entry-sweep", id, intake.EntrySweep{}, engine, admission); err != nil {
					t.Fatalf("sweep after the answer: %v", err)
				}
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("drain after the answer: %v", err)
				}
			}
			sweepAndDrain("inside-the-new-bound")
			if tried, got := publisher.snapshot(); tried != 1 || len(got) != 0 {
				t.Fatalf("the resumed root was not overdue yet: %+v after %d publish attempts", got, tried)
			}

			now = now.Add(workflow.ArchitectGateWake + time.Minute)
			sweepAndDrain("overdue-again")
			sweepAndDrain("overdue-after-delivery")
			if tried, got := publisher.snapshot(); tried != 2 || len(got) != 1 || got[0].topic != topic ||
				got[0].message != "design-gate-overdue on "+root.Key {
				t.Fatalf("after the resumed root became overdue: %+v after %d publish attempts, want one reminder to %s", got, tried, topic)
			}
		})
	}
}

func drainDesignGateReminderBehindBarrier(t *testing.T, ctx context.Context, runner *outbox, root record.Issue) {
	t.Helper()
	// Bypass the pool's fact gate as a second process would, to observe the database barrier itself.
	holderCtx := pg.Worker(ctx, pg.ClassFacts)
	barrier, err := runner.pool.BeginTx(holderCtx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatalf("begin the barrier holder's transaction: %v", err)
	}
	defer func() { _ = barrier.Rollback(holderCtx) }()
	if err := testpg.TakeExclusive(holderCtx, barrier); err != nil {
		t.Fatalf("take the project barrier: %v", err)
	}
	var pid int32
	if err := barrier.QueryRow(holderCtx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the barrier holder's backend: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- runner.RunOnce(ctx) }()
	finished := false
	testwait.Eventually(t, "the reminder settlement to wait for the project barrier or finish", func() bool {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("drain the obsolete reminder: %v", err)
			}
			finished = true
			return true
		default:
		}
		var waiting bool
		if err := barrier.QueryRow(holderCtx, `select exists (select 1 from pg_locks
			where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read whether settlement waits on the barrier holder: %v", err)
		}
		return waiting
	})

	const standing = `select
		exists (select from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'design-gate-overdue'),
		exists (select from architect_stalled_notices where issue = $1 and tree = $1 and generation = $2 and arm = 'slow-before-gate')`
	var queued, marked bool
	if err := barrier.QueryRow(holderCtx, standing, root.Key, int64(root.TreeRun())).Scan(&queued, &marked); err != nil {
		t.Fatalf("read the reminder and mark while holding the barrier: %v", err)
	}
	if !queued || !marked || finished {
		t.Fatalf("while the barrier was held: reminder queued = %t, admission marked = %t, drain finished = %t; want both rows to remain and settlement to wait", queued, marked, finished)
	}
	if err := barrier.Rollback(holderCtx); err != nil {
		t.Fatalf("release the project barrier: %v", err)
	}
	if err := testwait.Receive(t, "the obsolete reminder to finish after release", done); err != nil {
		t.Fatalf("drain the obsolete reminder: %v", err)
	}
	if err := runner.pool.QueryRow(ctx, standing, root.Key, int64(root.TreeRun())).Scan(&queued, &marked); err != nil {
		t.Fatalf("read the reminder and mark after release: %v", err)
	}
	if queued || marked {
		t.Fatalf("after release: reminder queued = %t, admission marked = %t; want both rows removed", queued, marked)
	}
}
