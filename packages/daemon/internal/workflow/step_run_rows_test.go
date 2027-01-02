package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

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

func (r runRow) runKey() string { return fmt.Sprintf("%s/%s/%d/%d", r.task, r.kind, r.place, r.starts) }

func runRows(t *testing.T, pool *pgxpool.Pool, key string) []runRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select issue, generation, task, kind, place, starts, role, claim, run, entry, entry_task, given_task,
		entry_from, entry_moved_back, plan_artifact, plan_version, branch, coalesce(pr_repo, ''), coalesce(pr_number, 0),
		coalesce(record->>'agent', '') from retained_runs where issue = $1 order by task, kind, place, starts`, key)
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

func addedRuns(before, after []runRow) []runRow {
	var added []runRow
	for _, run := range after {
		if !slices.ContainsFunc(before, func(was runRow) bool { return was.runKey() == run.runKey() }) {
			added = append(added, run)
		}
	}
	return added
}

func runOfKey(runs []runRow, key string) (runRow, bool) {
	at := slices.IndexFunc(runs, func(run runRow) bool { return run.runKey() == key })
	if at < 0 {
		return runRow{}, false
	}
	return runs[at], true
}

func TestEachStartWritesOneStepRunRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "tester", "reviewer", "acceptance:owner")
	for i, start := range []struct {
		why       string
		trigger   TriggerKind
		entered   claim.Role
		runs      claim.Role
		kind      string
		place     int
		starts    int64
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

func legacyTreeLifecycle(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	execSQL(t, pool, `insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', $1, 1, 'workflow')`, key)
}

type runningAtRelease struct {
	key      string
	at       phase.Phase
	place    record.TaskPlace
	held     bool
	noAgent  bool
	planned  bool
	runs     claim.Role
	complete TriggerKind
}

func TestTheStepRunMigrationDrivesEachRunningStepOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, pool, pending := storeBeforeTheStepRuns(t)
	step := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	issues := []runningAtRelease{
		{key: "LEGION-301", at: phase.Planning, place: step(1), planned: true, runs: claim.RolePlanner, complete: TriggerPlannerCompleted},
		{key: "LEGION-302", at: phase.Implementing, place: step(2), planned: true, runs: claim.RoleImplementer, complete: TriggerImplementationReady},
		{key: "LEGION-303", at: phase.Testing, place: step(3), planned: true, runs: claim.RoleTester, complete: TriggerTesterPassed},
		{key: "LEGION-304", at: phase.Reviewing, place: step(4), planned: true, runs: claim.RoleReviewer, complete: TriggerReviewApproved},
		{key: "LEGION-305", at: phase.Accepting, place: step(5), planned: true, noAgent: true, runs: claim.RoleArchitect, complete: TriggerSignOff},
		{key: "LEGION-306", at: phase.Retro, place: record.TaskPlace{Kind: record.PlaceRetro}, planned: true, runs: claim.RoleImplementer, complete: TriggerRetroCompleted},
		{key: "LEGION-307", at: phase.Merging, place: record.TaskPlace{Kind: record.PlaceMerge}, planned: true, runs: claim.RoleMerger},
		{key: "LEGION-308", at: phase.Testing, place: step(3), planned: true, held: true, noAgent: true, runs: claim.RoleTester, complete: TriggerTesterPassed},
		{key: "LEGION-309", at: phase.Implementing, place: step(2), runs: claim.RoleImplementer, complete: TriggerImplementationReady},
	}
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
		at, heldFrom := issue.at, any(nil)
		if issue.held {
			at, heldFrom = "held", string(issue.at)
		}
		legacyRoot(t, pool, issue.key, at, heldFrom, PhaseStatus(issue.at))
		if issue.held {
			execSQL(t, pool, `insert into phases (issue, role, step_task, step_place, claim, entry, entry_task, handoff_commit, rounds, verdict)
				values ($1, $2, 'a', $3, $4, 7, 'Test the widget.', '', 0, '')`,
				issue.key, string(issue.runs), issue.place.Position, treeRoleToken(t, issue.key, issue.runs))
		}
		execSQL(t, pool, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled,
			fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
			required_workflows, required_workflows_head, mergeability, merge_state, base)
			values ($1, 'sjawhar/legion', $2, $3, $4, now(), '[]', '[]', 0, 0, '[]', 1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE',
			'clean', 'main')`, issue.key, 300+n, claim.IssueBranch(issue.key), "head-"+issue.key)
		if issue.planned {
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
	execSQL(t, pool, `insert into dispatch_issues (key, project, status, parent, dispatch_seq)
		values ($1, 'LEGION', 'todo', $2, 1)`, waitingChild, waitingKey)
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

	held := storedIssue(t, pool, waitingKey)
	if wait := held.ChildrenWait; held.Phase != phase.AwaitingChildren || wait == nil || wait.Owner.String() != defaultTask ||
		wait.Owner.Generation() != 1 || wait.Start != phase.Testing || wait.Task != "Test the widget." || wait.Reason != "a child is open" ||
		!wait.Since.Equal(stepClock) {
		t.Fatalf("%s after the migration = phase %s holding %+v, want awaiting_children holding the start of testing of its task default, "+
			"with the text, reason and moment the release before wrote", waitingKey, held.Phase, wait)
	}
	var capturedWait bool
	if err := pool.QueryRow(ctx, `select legacy->'issue' @> jsonb_build_object(
		'children_wait_start', 'testing', 'children_wait_task', 'Test the widget.',
		'children_wait_reason', 'a child is open', 'children_wait_children', array[$2::text])
		from task_workflow_imports where issue = $1 and project = 'LEGION' and generation = 1`, waitingKey, waitingChild).
		Scan(&capturedWait); err != nil || !capturedWait {
		t.Fatalf("the import of %s kept the exact wait for %s: %t, %v", waitingKey, waitingChild, capturedWait, err)
	}
	before := runRows(t, pool, waitingKey)
	if _, ok := runOfKey(before, "default/step/3/1"); ok || len(before) != 2 {
		t.Fatalf("the runs of %s after the migration = %+v, want the two the release before ended and none of the held tester's step", waitingKey, before)
	}

	for _, issue := range issues {
		ran := fmt.Sprintf("%s/%s/%d/1", task(issue), issue.place.Kind, issue.place.Position)
		backfilled, ok := runOfKey(runRows(t, pool, issue.key), ran)
		if token := treeRoleToken(t, issue.key, issue.runs); !ok || backfilled.role != string(issue.runs) || backfilled.claim != token ||
			backfilled.run != string(record.RunOpen) || backfilled.branch != claim.IssueBranch(issue.key) {
			t.Fatalf("the backfilled run %s of %s = %+v (found %t), want it open as the %s on its claim %s and the issue's branch", ran, issue.key, backfilled, ok, issue.runs, token)
		}
		legacy := capturedStepRuns(t, pool, issue.key)
		id := StepID(issue.key, 1, record.StepPlace{Task: task(issue), Kind: string(issue.place.Kind), Place: issue.place.Position}, 1)
		if !slices.ContainsFunc(legacy.Runs, func(run store.LegacyTaskRun) bool {
			return run.ID(issue.key) == id && run.Generation == 1 && run.State == "open" && run.Claim == backfilled.claim &&
				run.Role == string(issue.runs) && run.Branch == claim.IssueBranch(issue.key) && run.PRNumber == backfilled.number
		}) {
			t.Fatalf("the import of %s captured %+v, want its open run %s of %s", issue.key, legacy.Runs, id, ran)
		}
		if issue.complete == "" {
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
			if result := applyFacts(t, pool, engine)("retry-"+issue.key, intake.RestartPhase{Issue: issue.key, Role: issue.runs, Claim: token}); result.Refusal == nil ||
				result.Refusal.Code != "TASK_WORKFLOW_OWNED_BY_DISPATCH" {
				t.Fatalf("the positional retry of %s returned %+v, want Dispatch ownership refusal", issue.key, result.Refusal)
			}
			if got := issueAt(t, pool, issue.key); got != issue.at {
				t.Fatalf("%s stands in %s after retry, want it still in %s", issue.key, got, issue.at)
			}
			if after := roleStartsOf(t, pool, issue.key, issue.runs); !reflect.DeepEqual(starts, after) {
				t.Fatalf("the refused retry changed the original start of entry 7 from %+v to %+v", starts, after)
			}
			if retried := runRows(t, pool, issue.key); !slices.Equal(retried, before) {
				t.Fatalf("the refused retry of %s changed the runs from %+v to %+v", issue.key, before, retried)
			}
		}
		move(t, pool, engine, issue.key, issue.complete, record.TaskPlace{}, record.PhaseRow{})
		if after := runRows(t, pool, issue.key); !slices.Equal(before, after) {
			t.Fatalf("the local transition of import-owned %s changed the runs from %+v to %+v", issue.key, before, after)
		}
	}

	waitStarts := superviseRowsOf(t, pool, waitingKey, "start")
	mirrorChild(t, pool, waitingChild, waitingKey, "done", 2)
	returnsFromChildren(t, pool, engine, waitingKey)
	if after := runRows(t, pool, waitingKey); !slices.Equal(before, after) {
		t.Fatalf("the end of the wait of imported %s changed the runs from %+v to %+v", waitingKey, before, after)
	}
	if back := storedIssue(t, pool, waitingKey); back.Phase != phase.Testing || back.ChildrenWait != nil {
		t.Fatalf("%s after its last child closed = phase %s holding %+v, want testing, where its held task stands, with the captured wait ended",
			waitingKey, back.Phase, back.ChildrenWait)
	}
	if after := superviseRowsOf(t, pool, waitingKey, "start"); !reflect.DeepEqual(waitStarts, after) {
		t.Fatalf("the end of the wait of %s changed its starts from %+v to %+v, want none added: Dispatch starts its tasks", waitingKey, waitStarts, after)
	}
}

func capturedStepRuns(t *testing.T, pool *pgxpool.Pool, issue string) store.LegacyTaskSource {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(t.Context(), `select legacy from task_workflow_imports where issue = $1 and project = 'LEGION' and generation = 1`, issue).Scan(&raw); err != nil {
		t.Fatalf("read the captured workflow of %s: %v", issue, err)
	}
	var legacy store.LegacyTaskSource
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatalf("decode the captured workflow of %s: %v", issue, err)
	}
	return legacy
}

func TestAnImportedRunDoesNotSplitWhenItsWorkerChangesProfile(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	issue := stepRoot(t, pool, phase.Implementing)
	seedAt(t, pool, issue, phase.Implementing)
	move(t, pool, engine, issue.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	token := treeRoleToken(t, issue.Key, claim.RoleTester)
	seedRunClaim(t, pool, issue.Key, claim.RoleTester, issue.Generation, "working", "ses-tester-"+issue.Key)
	execSQL(t, pool, `update claims set generation = 2 where token = $1`, token)
	execSQL(t, pool, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, $2, 'db1ffc4d-a450-4b8a-b803-2c3657e50af7', $3, '[]', '{}')`,
		issue.Key, issue.Project, issue.Generation)
	before := runRows(t, pool, issue.Key)
	if !slices.ContainsFunc(before, func(run runRow) bool {
		return run.role == string(claim.RoleTester) && run.claim == token && run.run == string(record.RunOpen)
	}) {
		t.Fatalf("the issue has no open retained tester run: %+v", before)
	}
	mustTake(t, "keep the relaunched tester's new profile", applyFacts(t, pool, engine)("profile-change", intake.ClaimLaunched{
		Issue: issue.Key, Claim: claim.Token(token), Generation: 2, Profile: "relaunched",
	}))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		launches, err := engine.store.AgentLaunches(t.Context(), tx, claim.Token(token), 0)
		if err != nil {
			return err
		}
		if actual := launches.At(2); actual == nil || actual.Profile != "relaunched" {
			t.Fatalf("the relaunched tester's actual profile was not recorded: %+v", launches)
		}
		return nil
	})
	if after := runRows(t, pool, issue.Key); !slices.Equal(before, after) {
		t.Fatalf("the profile change split the imported issue's runs from %+v to %+v", before, after)
	}
}
