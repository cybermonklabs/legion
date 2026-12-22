package store

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func writeQualifiedPlan(t *testing.T, tx pgx.Tx, issue string, generation uint64, version int, tasks ...record.PlanTask) {
	t.Helper()
	for i := range tasks {
		tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = issue, generation, version
	}
	v := record.PlanVersion{Issue: issue, Generation: generation, Version: version, Source: record.PlanSourceOwner,
		ArtifactID: "plan-md", GivenBy: "architect", GivenAt: time.Now().UTC()}
	if err := record.NewStore().PutPlan(t.Context(), tx, v, tasks, nil); err != nil {
		t.Fatal(err)
	}
}

func requireQualifiedPlan(t *testing.T, tx pgx.Tx, issue string, generation uint64, version int, state record.TaskState, want []record.TaskRef) {
	t.Helper()
	plan, err := record.NewStore().Plan(t.Context(), tx, issue, generation)
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil || plan.Version.Version != version {
		t.Fatalf("%s generation %d: plan = %+v, want version %d", issue, generation, plan, version)
	}
	task, ok := plan.TaskOf("test")
	if !ok || task.State != state || !slices.Equal(task.Qualified, want) || (want == nil && task.Qualified != nil) {
		t.Fatalf("%s generation %d: got task present=%t, state %q, qualified needs %#v; want state %q and needs %#v", issue, generation, ok, task.State, task.Qualified, state, want)
	}
}

func TestPutPlanRoundTripsQualifiedNeeds(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const issue = "LEGION-1"
	inTx(t, st, func(tx pgx.Tx) error {
		for i, refs := range [][]record.TaskRef{
			{{Issue: "LEGION-2", Block: "second-build", Task: "build"}, {Issue: "LEGION-3", Block: "third-build", Task: "build"}},
			{{Issue: "LEGION-2", Block: "second-check", Task: "check"}},
			nil,
		} {
			version := i + 1
			writeQualifiedPlan(t, tx, issue, 1, version, record.PlanTask{Task: "test", State: record.TaskWaiting, Qualified: refs})
			requireQualifiedPlan(t, tx, issue, 1, version, record.TaskWaiting, refs)
		}
		var stored string
		if err := tx.QueryRow(t.Context(), `select qualified_needs::text from plan_tasks where issue = $1 and generation = 1 and task = 'test'`, issue).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != "[]" {
			t.Fatalf("cleared qualified_needs = %s, want []", stored)
		}
		return nil
	})
}

func TestCarryPlanCopiesQualifiedNeeds(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const issue = "LEGION-1"
	refs := []record.TaskRef{{Issue: "LEGION-2", Block: "second-build", Task: "build"}}
	inTx(t, st, func(tx pgx.Tx) error {
		writeQualifiedPlan(t, tx, issue, 1, 1, record.PlanTask{Task: "test", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Qualified: refs})
		requireQualifiedPlan(t, tx, issue, 1, 1, record.TaskRunning, refs)
		for _, tc := range []struct {
			name       string
			generation uint64
			carried    bool
			state      record.TaskState
		}{
			{"restart_tasks", 2, false, record.TaskWaiting},
			{"keep_running_tasks", 3, true, record.TaskRunning},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := record.NewStore().CarryPlan(t.Context(), tx, issue, 1, tc.generation, tc.carried); err != nil {
					t.Fatal(err)
				}
				requireQualifiedPlan(t, tx, issue, tc.generation, 1, tc.state, refs)
			})
		}
		return nil
	})
}

func TestQualifiedNeedersReadsCurrentUnfinishedConsumers(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const target, other, control, candidate = "LEGION-1", "LEGION-9", "LEGION-2", "OTHER-3"
	first := record.TaskRef{Issue: target, Block: "z-block", Task: "z-step"}
	second := record.TaskRef{Issue: target, Block: "a-block", Task: "a-step"}
	unrelated := record.TaskRef{Issue: other, Block: first.Block, Task: first.Task}
	for _, tc := range []struct {
		name       string
		state      record.TaskState
		generation uint64
		ref        record.TaskRef
		included   bool
	}{
		{"waiting", record.TaskWaiting, 2, first, true},
		{"running", record.TaskRunning, 2, first, true},
		{"done", record.TaskDone, 2, first, false},
		{"left", record.TaskLeft, 2, first, false},
		{"older_generation", record.TaskWaiting, 1, first, false},
		{"different_issue", record.TaskWaiting, 2, unrelated, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
				($1, $1, 'LEGION', 'control', 'implementing', 2, 'in_progress', 'A', 1),
				($2, $2, 'OTHER', 'candidate', 'implementing', 2, 'in_progress', 'B', 1)`, control, candidate); err != nil {
				t.Fatal(err)
			}
			writeQualifiedPlan(t, tx, control, 2, 1,
				record.PlanTask{Task: "z-check", State: record.TaskWaiting, Qualified: []record.TaskRef{second}},
				record.PlanTask{Task: "a-check", State: record.TaskWaiting, Qualified: []record.TaskRef{first, unrelated, second}})
			task := record.PlanTask{Task: "test", State: tc.state, Qualified: []record.TaskRef{tc.ref}}
			if tc.state != record.TaskWaiting {
				task.Place = record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			}
			writeQualifiedPlan(t, tx, candidate, tc.generation, 1, task)
			requireQualifiedPlan(t, tx, candidate, tc.generation, 1, tc.state, []record.TaskRef{tc.ref})

			want := []record.QualifiedNeeder{
				{Issue: control, Generation: 2, Task: "a-check", State: record.TaskWaiting, Need: first},
				{Issue: control, Generation: 2, Task: "a-check", State: record.TaskWaiting, Need: second},
				{Issue: control, Generation: 2, Task: "z-check", State: record.TaskWaiting, Need: second},
			}
			if tc.included {
				want = append(want, record.QualifiedNeeder{Issue: candidate, Generation: 2, Task: "test", State: tc.state, Need: first})
			}
			got, err := record.NewStore().QualifiedNeeders(ctx, tx, target)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("QualifiedNeeders(%q) = %+v, %v, want %+v", target, got, err, want)
			}
		})
	}
}

const qualifiedNeedsRelease = "the release that stores qualified task needs"

func TestQualifiedNeedsMigrationRollsBackAndReapplies(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	const version = migrations.QualifiedNeeds
	const readNeeds = `select qualified_needs::text from plan_tasks where issue = 'LEGION-1' and task = 'test'`
	const index = `select indexdef from pg_indexes where schemaname = current_schema()
		and tablename = 'plan_tasks' and indexname = 'plan_tasks_qualified_needs'`
	migrateThrough(t, st, version-1)
	execAll(t, st, planSQL("LEGION-1", "test:waiting::0")...)
	if shape := columnShape(t, st, "plan_tasks", "qualified_needs"); shape != "" {
		t.Fatalf("qualified_needs before migration = %q, want no column", shape)
	}
	assertMigrated := func() {
		t.Helper()
		if applied := migrateThrough(t, st, version); applied != 1 {
			t.Fatalf("applied %d migrations, want this one", applied)
		}
		if got := rowsAsText(t, st, readNeeds); !slices.Equal(got, []string{"[]"}) {
			t.Fatalf("qualified_needs of the existing task = %v, want one empty array", got)
		}
		if got := rowsAsText(t, st, index); len(got) != 1 ||
			!strings.Contains(got[0], "USING gin (qualified_needs jsonb_path_ops)") ||
			!strings.Contains(got[0], "qualified_needs <> '[]'::jsonb") {
			t.Fatalf("qualified needs index = %v, want a jsonb_path_ops GIN index over nonempty needs", got)
		}
	}
	assertMigrated()
	execAll(t, st, `update plan_tasks set qualified_needs = '[{"issue":"LEGION-2","block":"build-block","task":"build"}]' where issue = 'LEGION-1'`)
	wayBack := wayBackOf(t, version, qualifiedNeedsRelease)
	for range 2 {
		execAll(t, st, wayBack)
		if got := columnShape(t, st, "plan_tasks", "qualified_needs"); got != "" {
			t.Fatalf("qualified_needs after rollback = %q, want no column", got)
		}
		if got := rowsAsText(t, st, index); len(got) != 0 {
			t.Fatalf("qualified needs index after rollback = %v, want none", got)
		}
	}
	assertMigrated()
}
