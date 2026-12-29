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
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	root, project, token := seedReadyArchitectBehindItsEntry(t, pool, records)
	engine := readyArchitectEngine(records, readyArchitectProject, log)
	admission := admit.New(records, engine, 1, readyArchitectProject, log)
	applyFactPass(t, pool, root.Key, "pass-before-the-ready", engine, admission)
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("a fact's pass over %s wrote %+v, want no start: a pass starts only a missing agent, the test's own premise", root.Key, starts)
	}
	sup, _ := newOutboxSupervisor(t, strings.ToLower(readyArchitectProject), t.TempDir())
	runner := &outbox{log: log, pool: pool, dispatchProject: readyArchitectProject, records: records, supervisor: sup,
		project: strings.ToLower(readyArchitectProject), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	w := &workflowRuntime{pool: pool, records: records, engine: engine, log: log, outbox: runner, readied: newWakeSet[claim.Token](), now: time.Now}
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
	wantReadiedEntry(t, pool, root.Key)
}

func TestAReadyArchitectThatTheTaskPathHoldsIsSentTheWorkOfItsEntryOnlyAfterTheTaskPathLetsItGo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root, _, token := seedReadyArchitectBehindItsEntry(t, pool, records)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with custody as (insert into task_issue_custody (issue) values ($1) returning team_run)
			insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
			select $1, 'converted-a', gen_random_uuid(), 1, $2, team_run from custody`, root.Key, string(token))
		return err
	}); err != nil {
		t.Fatalf("give the task path custody of %s: %v", token, err)
	}
	w := readiedEntryRuntime(pool, records, time.Now)

	if err := w.sendReadiedEntry(ctx, token); err != nil {
		t.Fatalf("send the ready architect the task path holds the work of its entry: %v", err)
	}
	if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
		t.Fatalf("the ready of an architect the task path holds wrote %+v, want no start: the claims/task route sends such a claim no owed entry (rule D6)", starts)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with launches as (delete from task_agent_launches where claim_token = $1 returning team_run)
			delete from task_issue_custody where team_run in (select team_run from launches)`, string(token))
		return err
	}); err != nil {
		t.Fatalf("take the task path's custody of %s away: %v", token, err)
	}
	if err := w.sendReadiedEntry(ctx, token); err != nil {
		t.Fatalf("send the ready architect the task path let go the work of its entry: %v", err)
	}
	wantReadiedEntry(t, pool, root.Key)
}

func TestAReadyArchitectWhoseRunStandsInADeclaredWaitIsSentTheWorkOfItsEntryOnlyWhenTheWaitNoLongerHoldsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lets func(t *testing.T, pool *store.Pool, records record.Store, root record.Issue, token claim.Token, clock *time.Time)
	}{
		{name: "the wait ends", lets: func(t *testing.T, pool *store.Pool, records record.Store, root record.Issue, token claim.Token, _ *time.Time) {
			t.Helper()
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				run, found, err := records.RunOfClaim(ctx, tx, root.Key, root.Generation, token)
				if err != nil || !found {
					return fmt.Errorf("read the run of %s (found %t): %v", token, found, err)
				}
				ended, err := records.EndRunWait(ctx, tx, run.Ref, run.Wait.ID, record.WaitTimeCame, "test", time.Now().UTC())
				if err == nil && !ended {
					err = fmt.Errorf("no standing wait of %s ended", token)
				}
				return err
			}); err != nil {
				t.Fatalf("end the architect's wait: %v", err)
			}
		}},
		{name: "the time of the wait comes", lets: func(_ *testing.T, _ *store.Pool, _ record.Store, _ record.Issue, _ claim.Token, clock *time.Time) {
			*clock = clock.Add(2 * time.Hour)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root, _, token := seedReadyArchitectBehindItsEntry(t, pool, records)
			clock := time.Now().UTC().Truncate(time.Microsecond)
			seedArchitectRetroWait(t, pool, records, root, token, clock, clock.Add(time.Hour))
			w := readiedEntryRuntime(pool, records, func() time.Time { return clock })

			if err := w.sendReadiedEntry(ctx, token); err != nil {
				t.Fatalf("send the ready architect that waits the work of its entry: %v", err)
			}
			if starts := sweptStarts(t, pool, root.Key); len(starts) != 0 {
				t.Fatalf("the ready of an architect whose run stands in a wait that is not due wrote %+v, want no start: the claims/task route sends such a claim no owed entry (rule D2)", starts)
			}
			tc.lets(t, pool, records, root, token, &clock)
			if err := w.sendReadiedEntry(ctx, token); err != nil {
				t.Fatalf("send the ready architect the work of its entry after %s: %v", tc.name, err)
			}
			wantReadiedEntry(t, pool, root.Key)
		})
	}
}

func TestAReadySubArchitectWaitsOnNoExclusiveTreeLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root, project, _ := seedReadyArchitectBehindItsEntry(t, pool, records)
	parent := root.Key
	child := record.Issue{Key: "ARCHREADY-901", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: readyArchitectProject, Tree: root.Key, Parent: &parent, Title: "a child", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "ARCHREADY-901"}
	putOutboxIssue(t, pool, records, child)
	sub, err := claim.NewToken(project, child.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	holding, release := context.WithTimeout(ctx, time.Minute)
	defer release()
	holder, err := pool.BeginTx(holding, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(holding, holder, pool.Project()); err != nil {
		t.Fatal(err)
	}
	w := readiedEntryRuntime(pool, records, time.Now)
	sending, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := w.sendReadiedEntry(sending, sub); err != nil {
		t.Fatalf("the ready of the sub-architect of %s = %v, want it done with no wait on the exclusive tree lock another transaction holds: the claims/task route takes that lock only for a root's architect", child.Key, err)
	}
	if starts := sweptStarts(t, pool, child.Key); len(starts) != 0 {
		t.Fatalf("the ready of the sub-architect of %s wrote %+v, want no start", child.Key, starts)
	}
}

const (
	readyArchitectProject = "ARCHREADY"
	readyArchitectEntry   = 2
)

func seedReadyArchitectBehindItsEntry(t *testing.T, pool *store.Pool, records record.Store) (record.Issue, string, claim.Token) {
	t.Helper()
	ctx := context.Background()
	root := record.Issue{Key: "ARCHREADY-900", Tree: "ARCHREADY-900", Project: readyArchitectProject, Title: "the root",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "ARCHREADY-900", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	project, err := claim.ProjectToken(readyArchitectProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, root); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, readyArchitectProject, root.Key); err != nil {
			return err
		}
		stored := workflow.ArchitectStartTask(workflow.ArchitectStart{
			Root: record.Issue{Key: root.Key, Tree: root.Key, Phase: phase.Admitted, Generation: 99}})
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: claim.RoleArchitect, Claim: token,
			Entry: readyArchitectEntry, EntryTask: stored, EntryRaisedAt: time.Now().UTC()}); err != nil {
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
	return root, project, token
}

func seedArchitectRetroWait(t *testing.T, pool *store.Pool, records record.Store, root record.Issue, token claim.Token, at, wakeAt time.Time) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, root.Key, root.Generation, root.Tree, at.Add(-time.Hour), true); err != nil {
			return err
		}
		if err := records.OpenTaskRetro(ctx, tx, record.TaskRetroKey{Issue: root.Key, Generation: root.Generation, Task: "default"},
			root.Tree, at, at, token, 0); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into step_starts (issue, generation, task, kind, attempt.place, attempt.starts, claim, started_at, run, role, entry, branch)
			values ($1, $2, 'default', 'retro', 0, 1, $3, $4, 'open', step_run_role($1, $2, 'default', 'retro', 0), 0, $5)`,
			root.Key, int64(root.Generation), string(token), at, claim.IssueBranch(root.Key)); err != nil {
			return err
		}
		run, found, err := records.RunOfClaim(ctx, tx, root.Key, root.Generation, token)
		if err != nil || !found {
			return fmt.Errorf("read the retro run of %s (found %t): %v", token, found, err)
		}
		if run.Role == claim.RoleArchitect {
			return fmt.Errorf("the retro run of %s has the role %s, which the wait route refuses a wait in", token, run.Role)
		}
		return records.PutRunWait(ctx, tx, run.Ref, token, record.RunWait{ID: "architect-retro-wait", WaitingOn: "the answer to the retro",
			WakeAt: wakeAt, DeclaredAt: at, Session: "ses"})
	}); err != nil {
		t.Fatalf("seed the retro run of %s that stands in a wait: %v", token, err)
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, standing, err := workflow.StandingWait(ctx, records, tx, root, token)
		if err == nil && !standing {
			err = fmt.Errorf("the wait of %s does not stand", token)
		}
		return err
	}); err != nil {
		t.Fatalf("the seed's own premise: %v", err)
	}
}

func readiedEntryRuntime(pool *store.Pool, records record.Store, now func() time.Time) *workflowRuntime {
	log := quietLogger()
	return &workflowRuntime{pool: pool, records: records, engine: readyArchitectEngine(records, readyArchitectProject, log), log: log, now: now}
}

func wantReadiedEntry(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	starts := sweptStarts(t, pool, issue)
	if len(starts) != 1 || starts[0].role != claim.RoleArchitect || starts[0].entry != readyArchitectEntry {
		t.Fatalf("the starts the ready wrote = %+v, want one: the architect's start of entry %d", starts, readyArchitectEntry)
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
