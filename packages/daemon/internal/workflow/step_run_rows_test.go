package workflow

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// runRow is one row of step_starts as these tests read it: its key, the role its step runs as, its
// claim and mark, the entry its start raised, the plan document and version it names, its branch
// and pull request, and the agent its kept start record names.
type runRow struct {
	issue      string
	generation int64
	task, kind string
	place      int
	starts     int64
	role       string
	claim, run string
	entry      int64
	entryTask  string
	given      string
	entryFrom  string
	movedBack  bool
	artifact   string
	version    int
	branch     string
	repo       string
	number     int
	agent      string
}

// runKey names a run of runs by its place and its count of starts.
func (r runRow) runKey() string { return fmt.Sprintf("%s/%s/%d/%d", r.task, r.kind, r.place, r.starts) }

// runRows is every run of key step_starts holds, by task, kind, place and count of starts.
func runRows(t *testing.T, pool *pgxpool.Pool, key string) []runRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select issue, generation, task, kind, place, starts, role, claim, run, entry, entry_task, given_task,
		entry_from, entry_moved_back, plan_artifact, plan_version, branch, coalesce(pr_repo, ''), coalesce(pr_number, 0),
		coalesce(record->>'agent', '') from step_starts where issue = $1 order by task, kind, place, starts`, key)
	if err != nil {
		t.Fatalf("read the runs of %s: %v", key, err)
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (runRow, error) {
		var r runRow
		err := row.Scan(&r.issue, &r.generation, &r.task, &r.kind, &r.place, &r.starts, &r.role, &r.claim, &r.run, &r.entry, &r.entryTask, &r.given,
			&r.entryFrom, &r.movedBack, &r.artifact, &r.version, &r.branch, &r.repo, &r.number, &r.agent)
		return r, err
	})
	if err != nil {
		t.Fatalf("read the runs of %s: %v", key, err)
	}
	return runs
}

// addedRuns is each run of after whose place and count no run of before has.
func addedRuns(before, after []runRow) []runRow {
	var added []runRow
	for _, run := range after {
		if !slices.ContainsFunc(before, func(was runRow) bool { return was.runKey() == run.runKey() }) {
			added = append(added, run)
		}
	}
	return added
}

// runOfKey is the run of runs at the place and count of starts key names (runRow.runKey), and
// whether runs hold one.
func runOfKey(runs []runRow, key string) (runRow, bool) {
	at := slices.IndexFunc(runs, func(run runRow) bool { return run.runKey() == key })
	if at < 0 {
		return runRow{}, false
	}
	return runs[at], true
}

// Each start of a step writes one row for its run (record.Store.StartRun): its issue, its
// generation, the document and the version of the plan in force, its task, its place, its count of
// starts, the role its step runs as, the full claim token of its agent, which its kept start record
// names too, the entry its start raised, one above the role's last, the text sent, the task
// composed, the phase it moved from and whether that move was a move back, which the run alone
// keeps (record.RunEntry), and its branch and the pull request of that branch. An owner's plan of
// today's steps walks each kind of step: each step, the owner's acceptance among them, which raises
// no entry and runs as the issue's own architect, on its claim, the retro, the implementer's, and
// the merge, the merger's. The tester's fail starts the implementer's step a second time, and the
// next pass the tester's: each second start adds a row of its own at the count 2, beside the first,
// which its end left ended, each of the two the role of its place.
//
// The fault it catches is a start that writes over the run its place ran before (its control:
// record's StartRun ending `return insertRun(ctx, tx, describe, issue, place, starts, start)` read as
// `if _, err := tx.Exec(ctx, "delete from step_starts where issue = $1 and task = $2 and kind = $3 and place = $4", issue, place.Task, place.Kind, place.Place); err != nil { return Run{}, err }; return insertRun(ctx, tx, describe, issue, place, starts, start)`,
// under which the second start of a place leaves one row of it where the test wants two).
func TestEachStartWritesOneStepRunRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "tester", "reviewer", "acceptance:owner")
	for i, start := range []struct {
		why     string
		trigger TriggerKind
		// entered is the role whose entry the start raised on its run; "" for the owner's
		// acceptance, which raises no entry.
		entered claim.Role
		// runs is the role its step runs as, whose own claim token runs it.
		runs   claim.Role
		kind   string
		place  int
		starts int64
		// entry is the number the start raised, one above the entered role's last, from the phase
		// the move left, and whether that move went back; 0, "" and false for no entry.
		entry     int64
		from      phase.Phase
		movedBack bool
	}{
		{"the gate's opening", TriggerGateOpened, claim.RolePlanner, claim.RolePlanner, record.PlaceStep, 1, 1, 1, phase.Admitted, false},
		{"the planner's completion", TriggerPlannerCompleted, claim.RoleImplementer, claim.RoleImplementer, record.PlaceStep, 2, 1, 1, phase.Planning, false},
		{"the implementer's completion", TriggerImplementationReady, claim.RoleTester, claim.RoleTester, record.PlaceStep, 3, 1, 1, phase.Implementing, false},
		{"the tester's fail", TriggerTesterFailed, claim.RoleImplementer, claim.RoleImplementer, record.PlaceStep, 2, 2, 2, phase.Testing, true},
		{"the implementer's second completion", TriggerImplementationReady, claim.RoleTester, claim.RoleTester, record.PlaceStep, 3, 2, 2, phase.Implementing, false},
		{"the tester's pass", TriggerTesterPassed, claim.RoleReviewer, claim.RoleReviewer, record.PlaceStep, 4, 1, 1, phase.Testing, false},
		{"the review's approval", TriggerReviewApproved, "", claim.RoleArchitect, record.PlaceStep, 5, 1, 0, "", false},
		{"the owner's sign-off", TriggerSignOff, claim.RoleImplementer, claim.RoleImplementer, record.PlaceRetro, 0, 1, 3, phase.Accepting, false},
		{"the retro's completion", TriggerRetroCompleted, claim.RoleMerger, claim.RoleMerger, record.PlaceMerge, 0, 1, 1, phase.Retro, false},
	} {
		before := runRows(t, pool, root.Key)
		move(t, pool, engine, root.Key, start.trigger, record.TaskPlace{}, record.PhaseRow{})
		if i == 0 {
			walksTodaysLine(t, pool, root.Key, root.Generation)
		}
		after := runRows(t, pool, root.Key)
		added := addedRuns(before, after)
		if len(added) != 1 || len(after) != len(before)+1 {
			t.Fatalf("%s left the runs\n%+v\nafter\n%+v\nwant one row more, its start's", start.why, after, before)
		}
		token := treeRoleToken(t, root.Key, start.runs)
		want := runRow{issue: root.Key, generation: 1, task: "a", kind: start.kind, place: start.place, starts: start.starts,
			role: string(start.runs), claim: token, run: string(record.RunOpen), entry: start.entry, entryFrom: string(start.from),
			movedBack: start.movedBack, artifact: "plan-artifact", version: 2, branch: claim.IssueBranch(root.Key), repo: "sjawhar/legion",
			number: 42, agent: token}
		if start.entered != "" {
			// The text sent and the task composed are the run's alone: each stands on the run, and
			// the run is compared whole below.
			if added[0].entryTask == "" || added[0].given == "" {
				t.Fatalf("%s raised the %s's run %+v, want its entry's text and its task on it", start.why, start.entered, added[0])
			}
			want.entryTask, want.given = added[0].entryTask, added[0].given
		}
		if added[0] != want {
			t.Fatalf("%s wrote the run\n%+v\nwant\n%+v", start.why, added[0], want)
		}
	}
	for place, role := range map[string]claim.Role{"a/step/2": claim.RoleImplementer, "a/step/3": claim.RoleTester} {
		first, ran := runOfKey(runRows(t, pool, root.Key), place+"/1")
		second, again := runOfKey(runRows(t, pool, root.Key), place+"/2")
		if !ran || !again || first.run != string(record.RunEnded) || second.run != string(record.RunEnded) ||
			first.role != string(role) || second.role != string(role) {
			t.Fatalf("the runs of %s = %+v (%t) and %+v (%t), want two, the counts 1 and 2, each ended and each the %s's", place, first, ran, second, again, role)
		}
	}
}

// storeBeforeTheStepRuns is a pool on a database of its own carrying every embedded migration below
// the step runs (stepRunsMigration), as the release before them leaves the database, each applied
// with its version row as store.apply applies it, the version column widened at the first
// timestamped one (storeBeforeTheReviewedHead), and the store that migrates it on. It answers too
// how many migrations the deploy's Migrate then applies: every embedded migration from the step
// runs on, the step runs first, none of which the release before holds.
func storeBeforeTheStepRuns(t *testing.T) (*store.Store, *pgxpool.Pool, int) {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.Database(t, "legion_workflow_step_runs_upgrade")
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database of the release before the step runs: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	from := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version >= stepRunsMigration })
	if from < 0 || all[from].Version != stepRunsMigration {
		t.Fatalf("the embedded migrations hold no %d", stepRunsMigration)
	}
	widened := false
	for _, migration := range all[:from] {
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open a pool on the database of the release before: %v", err)
	}
	t.Cleanup(pool.Close)
	return st, pool, len(all) - from
}

// legacyTreeLifecycle opens key's tree lifecycle in project LEGION as the release before the step
// runs opened a new one, in plain SQL: one row at epoch 1 under the workflow's authority, which
// that release's treelifecycle.Open inserted under its fact lock. This release's Open takes the
// project barrier first, and the barrier's functions come with the tree_locks migration
// (20261212082621), after the step runs, so a database standing at the release before has none to
// take, as the daemon's has none until its Migrate has run.
func legacyTreeLifecycle(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	execSQL(t, pool, `insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', $1, 1, 'workflow')`, key)
}

// runningAtRelease is one issue the release before left running, as these tests seed it: where its
// task stands, the step it runs there and the role that runs it, whether that run was opened with
// no agent, the completion that moves it on and the step that completion starts.
type runningAtRelease struct {
	key      string
	at       phase.Phase
	place    record.TaskPlace
	held     bool
	noAgent  bool
	planned  bool
	runs     claim.Role
	complete TriggerKind
	next     string
	nextRole claim.Role
}

// TestTheStepRunMigrationBackfillsEachRunningStep's half that this package can run, since the store
// package cannot import the workflow: issues the release before left running, on a project whose
// default_steps are `implementer reviewer`, go on through the workflow after the migration. One
// issue runs at each phase of today's line, each on an owner's plan of today's steps, with the run
// of each place before it ended and the run of its step open, and the pull request of its branch:
// the owner's acceptance's run opened with no agent by an earlier release, as was the run of the
// tester's step of a held issue, held from testing. One issue runs with no plan rows, in
// implementing. After the migration each place's latest run holds the role of its place in the plan
// rows in force at the upgrade and names the full claim of that role, the issue with no plan rows
// has a plan of one task, default, of today's steps (record.TodaysSteps), not the project's two, and
// each issue goes on: its step's completion ends its backfilled run, and the step it starts runs as
// its role on that role's claim, on the issue's branch and its pull request. The hold migration
// releases the old tester hold and queues the numbered entry it backfilled. An operator retry
// resends that same entry without opening another run; the tester's pass then ends that run and
// starts the reviewer's step. The issue with no plan rows starts its tester's step,
// the next of today's line, not its reviewer's, the next of the project's steps. The merging
// issue's merge, a run of the merger's own claim, is read and not driven: its completion is
// GitHub's merge, which starts no step.
//
// The faults it catches, each with its control in the migration (the store half's three): an issue
// with no plan rows the backfill skips (it holds no plan after the migration), one given the
// project's steps (its next step is the reviewer's), and a running step given another role's claim
// (the owner's acceptance's run names the implementer's claim).
func TestTheStepRunMigrationDrivesEachRunningStepOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, pool, pending := storeBeforeTheStepRuns(t)
	step := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	issues := []runningAtRelease{
		{key: "LEGION-301", at: phase.Planning, place: step(1), planned: true, runs: claim.RolePlanner, complete: TriggerPlannerCompleted,
			next: "a/step/2/1", nextRole: claim.RoleImplementer},
		{key: "LEGION-302", at: phase.Implementing, place: step(2), planned: true, runs: claim.RoleImplementer, complete: TriggerImplementationReady,
			next: "a/step/3/1", nextRole: claim.RoleTester},
		{key: "LEGION-303", at: phase.Testing, place: step(3), planned: true, runs: claim.RoleTester, complete: TriggerTesterPassed,
			next: "a/step/4/1", nextRole: claim.RoleReviewer},
		{key: "LEGION-304", at: phase.Reviewing, place: step(4), planned: true, runs: claim.RoleReviewer, complete: TriggerReviewApproved,
			next: "a/step/5/1", nextRole: claim.RoleArchitect},
		{key: "LEGION-305", at: phase.Accepting, place: step(5), planned: true, noAgent: true, runs: claim.RoleArchitect, complete: TriggerSignOff,
			next: "a/retro/0/1", nextRole: claim.RoleImplementer},
		{key: "LEGION-306", at: phase.Retro, place: record.TaskPlace{Kind: record.PlaceRetro}, planned: true, runs: claim.RoleImplementer,
			complete: TriggerRetroCompleted, next: "a/merge/0/1", nextRole: claim.RoleMerger},
		{key: "LEGION-307", at: phase.Merging, place: record.TaskPlace{Kind: record.PlaceMerge}, planned: true, runs: claim.RoleMerger},
		{key: "LEGION-308", at: phase.Testing, place: step(3), planned: true, held: true, noAgent: true, runs: claim.RoleTester,
			complete: TriggerTesterPassed, next: "a/step/4/1", nextRole: claim.RoleReviewer},
		{key: "LEGION-309", at: phase.Implementing, place: step(2), runs: claim.RoleImplementer, complete: TriggerImplementationReady,
			next: "default/step/3/1", nextRole: claim.RoleTester},
	}
	// The places of today's line in its order, each a place of the task, and its role.
	line := []struct {
		place record.TaskPlace
		role  claim.Role
	}{
		{step(1), claim.RolePlanner}, {step(2), claim.RoleImplementer}, {step(3), claim.RoleTester}, {step(4), claim.RoleReviewer},
		{step(5), claim.RoleArchitect}, {record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleImplementer},
		{record.TaskPlace{Kind: record.PlaceMerge}, claim.RoleMerger},
	}
	task := func(issue runningAtRelease) string {
		if issue.planned {
			return "a"
		}
		return defaultTask
	}
	for n, issue := range issues {
		// The issue is written in the release before's columns, as that release writes it: its
		// phase, and the phase its hold is from, which that release writes itself. This release's
		// write of one names the issue's own state (record.Store.PutStanding writes issue_state), a
		// column the step runs add.
		at, heldFrom := issue.at, any(nil)
		if issue.held {
			at, heldFrom = "held", string(issue.at)
		}
		legacyRoot(t, pool, issue.key, at, heldFrom, PhaseStatus(issue.at))
		if issue.held {
			// The predecessor keeps the numbered entry on its phases row, with no completion yet.
			execSQL(t, pool, `insert into phases (issue, role, step_task, step_place, claim, handoff_commit, rounds, verdict, entry, entry_task)
				values ($1, $2, 'a', $3, $4, '', 0, '', 7, 'Test the widget.')`,
				issue.key, string(issue.runs), issue.place.Position, treeRoleToken(t, issue.key, issue.runs))
		}
		// The pull request is written in the release before's columns: this release's write of one
		// names the run's columns of step_starts (record.Store.PutPullRequest), which that release
		// has not.
		execSQL(t, pool, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled,
			fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
			required_workflows, required_workflows_head, mergeability, merge_state, base)
			values ($1, 'sjawhar/legion', $2, $3, $4, now(), '[]', '[]', 0, 0, '[]', 1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE',
			'clean', 'main')`, issue.key, 300+n, claim.IssueBranch(issue.key), "head-"+issue.key)
		if issue.planned {
			// The owner's plan of today's steps, its task a standing at the issue's place, running,
			// or held at it for the failed claim, written in the release before's columns as that
			// release writes them: this release's reads and writes of a plan task name
			// plan_tasks.hold_origin_unknown, which the step runs add.
			state := "running"
			if issue.held {
				state = "held"
			}
			execSQL(t, pool, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ($1, 1, 2, 'owner', 'plan-artifact', $2, $3)`, issue.key, treeRoleToken(t, issue.key, claim.RoleArchitect), stepClock)
			execSQL(t, pool, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
				values ($1, 1, 'a', 2, 'Build the widget.', $2, $3, $4)`, issue.key, state, issue.place.Kind, issue.place.Position)
			execSQL(t, pool, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
				select $1, 1, 'a', s.position, s.role, s.type, s.agent_key, '' from (values (1, 'planner', 'planning', ''),
					(2, 'implementer', 'implementation', ''), (3, 'tester', 'testing', ''), (4, 'reviewer', 'review', ''),
					(5, 'acceptance', 'review', 'owner')) s (position, role, type, agent_key)`, issue.key)
		}
		// The release before's rows of step_starts: the run of each place of the line before the
		// issue's ended, and the run of its own place open, each with the agent its start wrote.
		var values []string
		for _, at := range line {
			run := "ended"
			if at.place == issue.place {
				run = "open"
			}
			agent := treeRoleToken(t, issue.key, at.role)
			if at.place == issue.place && issue.noAgent {
				agent = ""
			}
			values = append(values, fmt.Sprintf("('%s', '%s', '%s', %d, 1, '%s', '%s')", issue.key, task(issue), at.place.Kind, at.place.Position, agent, run))
			if at.place == issue.place {
				break
			}
		}
		execSQL(t, pool, `insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
			select issue, task, kind, place, starts, agent, '2026-12-01T01:00:00Z', run,
				jsonb_build_object('task', task, 'kind', kind, 'step', place, 'agent', agent, 'generation', 1)
			from (values `+strings.Join(values, ", ")+`) s (issue, task, kind, place, starts, agent, run)`)
	}
	// waitingKey, a released parent with no plan rows that the release before left waiting in
	// awaiting_children on its open Dispatch child waitingChild, holding the start of testing, its
	// implementer's run ended: the issue and its runs are written in plain SQL in the release
	// before's columns (no writer of this release made them), the wait's task text, reason, moment
	// and children among them.
	const waitingKey, waitingChild = "LEGION-310", "LEGION-311"
	execSQL(t, pool, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo,
		default_branch, github_repo, children_wait_start, children_wait_task, children_wait_reason, children_wait_since,
		children_wait_children, children_waited_at) values ($1, $1, 'LEGION', $1, 'awaiting_children', 1, 'in_progress', 'U', 1,
		'sjawhar/legion', 'main', 'sjawhar/legion', 'testing', 'Test the widget.', 'a child is open', $2, $3, $2)`,
		waitingKey, stepClock, []string{waitingChild})
	legacyTreeLifecycle(t, pool, waitingKey)
	execSQL(t, pool, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled,
		fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
		required_workflows, required_workflows_head, mergeability, merge_state, base)
		values ($1, 'sjawhar/legion', 310, $2, $3, now(), '[]', '[]', 0, 0, '[]', 1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE',
		'clean', 'main')`, waitingKey, claim.IssueBranch(waitingKey), "head-"+waitingKey)
	execSQL(t, pool, `insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
		select $1, 'default', 'step', s.place, 1, s.agent, '2026-12-01T01:00:00Z', 'ended',
			jsonb_build_object('task', 'default', 'kind', 'step', 'step', s.place, 'agent', s.agent, 'generation', 1)
		from (values (1, $2), (2, $3)) s (place, agent)`, waitingKey, treeRoleToken(t, waitingKey, claim.RolePlanner),
		treeRoleToken(t, waitingKey, claim.RoleImplementer))
	mirrorChild(t, pool, waitingChild, waitingKey, "todo", 1)
	// The deploy's Migrate applies the step runs and every migration after them, the owner of a
	// wait on open children (20261209072212_children_wait_owner) among them, and nothing else.
	if applied, err := st.Migrate(ctx); err != nil || applied != pending {
		t.Fatalf("the deploy's migrate over the release before = %d migrations, %v; want the %d from the step runs on", applied, err, pending)
	}

	engine := stepEngine(nil)
	engine.cfg.DefaultSteps = []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}
	var defaults *record.StoredPlan
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		defaults, err = record.NewStore().Plan(t.Context(), tx, "LEGION-309", 1)
		return err
	})
	if defaults == nil || len(defaults.Tasks) != 1 || defaults.Tasks[0].Task != defaultTask || !slices.Equal(stepsOfTask(defaults, defaultTask), stepsOfTask(&record.StoredPlan{Steps: map[string][]record.PlanStep{defaultTask: record.TodaysSteps}}, defaultTask)) {
		t.Fatalf("the plan of LEGION-309, which had no plan rows, after the migration = %+v, want one task default of today's steps %v, not the project's two",
			defaults, record.TodaysSteps)
	}
	for _, issue := range issues {
		ran := fmt.Sprintf("%s/%s/%d/1", task(issue), issue.place.Kind, issue.place.Position)
		backfilled, ok := runOfKey(runRows(t, pool, issue.key), ran)
		if token := treeRoleToken(t, issue.key, issue.runs); !ok || backfilled.role != string(issue.runs) || backfilled.claim != token ||
			backfilled.run != string(record.RunOpen) || backfilled.branch != claim.IssueBranch(issue.key) {
			t.Fatalf("the backfilled run %s of %s = %+v (found %t), want it open as the %s on its claim %s and the issue's branch", ran, issue.key, backfilled, ok, issue.runs, token)
		}
		if issue.next == "" {
			continue
		}
		before := runRows(t, pool, issue.key)
		if issue.held {
			if got := issueAt(t, pool, issue.key); got != issue.at {
				t.Fatalf("%s stands in %s after migration, want %s before any retry", issue.key, got, issue.at)
			}
			token := claim.Token(backfilled.claim)
			starts := roleStartsOf(t, pool, issue.key, issue.runs)
			if len(starts) != 1 || starts[0].Entry != 7 || startClaim(t, issue.key, starts[0]) != token {
				t.Fatalf("the migration queued %+v, want one start of backfilled entry 7 on %s", starts, token)
			}
			if result := applyFacts(t, pool, engine)("retry-"+issue.key, intake.RestartPhase{Issue: issue.key, Role: issue.runs, Claim: token}); result.Refusal != nil {
				t.Fatalf("the retry of %s was refused: %+v", issue.key, result.Refusal)
			}
			if got := issueAt(t, pool, issue.key); got != issue.at {
				t.Fatalf("%s stands in %s after retry, want it still in %s", issue.key, got, issue.at)
			}
			starts = roleStartsOf(t, pool, issue.key, issue.runs)
			if len(starts) != 1 || starts[0].Entry != 7 || !starts[0].ResendEntry || startClaim(t, issue.key, starts[0]) != token {
				t.Fatalf("the retry queued %+v, want one resend of backfilled entry 7 on %s", starts, token)
			}
			want := slices.Clone(before)
			at := slices.IndexFunc(want, func(row runRow) bool { return row.runKey() == ran })
			if at < 0 {
				t.Fatalf("no backfilled run %s of %s before the retry", ran, issue.key)
			}
			want[at].given = "Test the widget. Reason: the operator retried this phase's worker."
			if retried := runRows(t, pool, issue.key); !slices.Equal(retried, want) {
				t.Fatalf("the retry of %s left the runs\n%+v\nwant the same runs with only the retry's task updated\n%+v",
					issue.key, retried, want)
			}
		}
		move(t, pool, engine, issue.key, issue.complete, record.TaskPlace{}, record.PhaseRow{})
		after := runRows(t, pool, issue.key)
		if ended, _ := runOfKey(after, ran); ended.run != string(record.RunEnded) || ended.claim != backfilled.claim {
			t.Fatalf("the backfilled run %s of %s after its step went on = %+v, want it ended on its claim %s", ran, issue.key, ended, backfilled.claim)
		}
		added := addedRuns(before, after)
		token := treeRoleToken(t, issue.key, issue.nextRole)
		if len(added) != 1 || added[0].runKey() != issue.next || added[0].role != string(issue.nextRole) || added[0].claim != token ||
			added[0].run != string(record.RunOpen) || added[0].branch != claim.IssueBranch(issue.key) || added[0].number == 0 {
			t.Fatalf("%s's step went on to the runs %+v, want one, %s, open as the %s on its claim %s, the issue's branch and its pull request",
				issue.key, added, issue.next, issue.nextRole, token)
		}
	}

	// The waiting parent's conversion starts no work: its task default, of today's steps, stands
	// at the start the wait holds, its owner, with no run of it, and the wait keeps its start, task
	// text, reason and moment.
	held := storedIssue(t, pool, waitingKey)
	if wait := held.ChildrenWait; held.Phase != phase.AwaitingChildren || wait == nil || wait.Owner.String() != defaultTask ||
		wait.Owner.Generation() != 1 || wait.Start != phase.Testing || wait.Task != "Test the widget." || wait.Reason != "a child is open" ||
		!wait.Since.Equal(stepClock) {
		t.Fatalf("%s after the migration = phase %s holding %+v, want awaiting_children holding the start of testing of its task default, "+
			"with the text, reason and moment the release before wrote", waitingKey, held.Phase, wait)
	}
	before := runRows(t, pool, waitingKey)
	if _, ok := runOfKey(before, "default/step/3/1"); ok || len(before) != 2 {
		t.Fatalf("the runs of %s after the migration = %+v, want the two the release before ended and none of the held tester's step", waitingKey, before)
	}
	// The child finishes, and the return releases the held start on the task's own place, role and
	// claim, once.
	mirrorChild(t, pool, waitingChild, waitingKey, "done", 2)
	returnsFromChildren(t, pool, engine, waitingKey)
	added := addedRuns(before, runRows(t, pool, waitingKey))
	token := treeRoleToken(t, waitingKey, claim.RoleTester)
	if len(added) != 1 || added[0].runKey() != "default/step/3/1" || added[0].role != string(claim.RoleTester) || added[0].claim != token ||
		added[0].run != string(record.RunOpen) || added[0].branch != claim.IssueBranch(waitingKey) || added[0].number == 0 {
		t.Fatalf("the return of %s started the runs %+v, want one, default/step/3/1, open as the tester on its claim %s, the issue's branch and its pull request",
			waitingKey, added, token)
	}
	if back := storedIssue(t, pool, waitingKey); back.Phase != phase.Testing || back.ChildrenWait != nil {
		t.Fatalf("%s after the return = phase %s holding %+v, want testing, the start it held, holding no wait", waitingKey, back.Phase, back.ChildrenWait)
	}
}
