package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const savedStartPullVersion = 20261211171401
const savedStartPullRelease = "the release that keeps a saved start's pull-request selection"

// Removing the snapshot and provenance keys makes this the complete old row in either direction.
const savedStartRows = `select 'issue ' || (to_jsonb(i) - array['children_wait_pull_known', 'children_wait_pull_repo', 'children_wait_pull_number'])::text
	from issues i
	union all select 'task ' || (to_jsonb(t) - array['start_pull_known', 'start_pull_repo', 'start_pull_number', 'start_first'])::text from plan_tasks t
	union all select 'run ' || (to_jsonb(r) - array['given_pull_known', 'given_pull_repo', 'given_pull_number'])::text from step_starts r
	order by 1`

const savedStartColumns = `select count(*)::text from information_schema.columns where table_schema = current_schema()
	and (table_name = 'issues' and column_name in ('children_wait_pull_known', 'children_wait_pull_repo', 'children_wait_pull_number')
	or table_name = 'plan_tasks' and column_name in ('start_pull_known', 'start_pull_repo', 'start_pull_number', 'start_first')
	or table_name = 'step_starts' and column_name in ('given_pull_known', 'given_pull_repo', 'given_pull_number'))`

// The additive snapshot migration leaves legacy text unknown and first-start provenance false,
// rather than inferring either. Its way back discards only selection and provenance metadata, not
// saved work or other rows; its roll forward restores unknown/false defaults. The fixture takes
<<<<<<< HEAD
// 20261217084907_core_agent_wait out of order before it writes a row, since record's reads of the
// issue and its plan name plan_tasks.agent_wait_effect; that migration only adds a column with a
// default, which the rows read before and after this migration hold alike.
// The current issue reader also needs the close-wait and next-change request columns.
||||||| merged common ancestors
// 20261217084907_core_agent_wait out of order before it writes a row, since record's reads of the
// issue and its plan name plan_tasks.agent_wait_effect; that migration only adds a column with a
// default, which the rows read before and after this migration hold alike.
=======
// coreAgentWaitVersion and startFreshVersion out of order before it writes a
// row, since record's reads of the issue and its plan name plan_tasks.agent_wait_effect and
// plan_tasks.start_fresh; those migrations only add a column with a default, which the rows read
// before and after this migration hold alike.
>>>>>>> refs/ft/11862-parent-sg6
func TestTheSavedStartPullMigrationPreservesLegacyWorkAndRollsBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, savedStartPullVersion-1)
	applyVersion(t, st, coreAgentWaitVersion)
<<<<<<< HEAD
	applyVersion(t, st, migrations.ObservedCloseWaits)
	applyVersion(t, st, migrations.NextChangeRequest)
||||||| merged common ancestors
=======
	applyVersion(t, st, startFreshVersion)
>>>>>>> refs/ft/11862-parent-sg6
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, children_wait_start, children_wait_task, children_wait_reason,
		children_wait_since, children_wait_owner, children_wait_children)
		values ('LEGION-804', 'LEGION-804', 'LEGION', 'saved starts', 'awaiting_children', 1, 'in_progress', 'A', 1,
		'acme/widgets', 'acme/widgets', 'main', 'implementing', 'the kept child task', 'a child is open',
		'2026-12-10T12:00:00Z', 'a', '{LEGION-805}')`)
	execAll(t, st, planSQL("LEGION-804", "a:running:step:1")...)
	execAll(t, st,
		`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		values ('LEGION-804', 1, 'a', 1, 'implementer', 'implementation', '', 'implementer')`,
		`update plan_tasks set step_wait = 'agent', step_wait_since = '2026-12-10T12:00:00Z',
		step_wait_from = 'testing', start_report = 'old report and own pull-request text', start_task = 'the kept waited task',
		start_reason = 'send it again', start_moved_back = true where issue = 'LEGION-804'`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task,
		given_task, branch, pr_repo, pr_number, role, start_commit, end_commit)
		values ('LEGION-804', 1, 'a', 'step', 1, 1, 'legion-legion-legion-804-implementer', '2026-12-10T11:00:00Z',
		'ended', 2, 'the entry task', 'the kept given task', 'legion/LEGION-804', 'acme/widgets', 42, 'implementer', 'head-x', 'end-x')`)
	before := rowsAsText(t, st, savedStartRows)
	assertRows := func() {
		t.Helper()
		if got := rowsAsText(t, st, savedStartRows); !reflect.DeepEqual(got, before) {
			t.Fatalf("saved work and other row data = %q, want unchanged %q", got, before)
		}
	}
	assertSnapshots := func(want record.PullRequestSnapshot, first bool) {
		t.Helper()
		if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(ctx, tx, "LEGION-804")
			if err != nil {
				return err
			}
			if issue == nil || issue.ChildrenWait == nil || issue.ChildrenWait.TaskPull != want {
				t.Fatalf("the stored child wait = %+v, want snapshot %+v", issue, want)
			}
			planned, err := records.Plan(ctx, tx, "LEGION-804", 1)
			if err != nil {
				return err
			}
			if planned == nil || len(planned.Tasks) != 1 || planned.Tasks[0].StartPull != want {
				t.Fatalf("the stored waited start = %+v, want snapshot %+v", planned, want)
			}
			if planned.Tasks[0].StartFirst != first {
				t.Fatalf("the stored first-start marker = %t, want %t", planned.Tasks[0].StartFirst, first)
			}
			run, found, err := records.LatestRun(ctx, tx, "LEGION-804", record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1})
			if err != nil {
				return err
			}
			if !found || run.Entry.GivenPull != want {
				t.Fatalf("the stored given task = %+v, found %t, want snapshot %+v", run.Entry, found, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := migrateThrough(t, st, savedStartPullVersion); got != 1 {
		t.Fatalf("the upgrade applied %d migrations, want this one", got)
	}
	if got := rowsAsText(t, st, savedStartColumns); !reflect.DeepEqual(got, []string{"10"}) {
		t.Fatalf("saved-start columns after the upgrade = %v, want ten", got)
	}
	assertSnapshots(record.PullRequestSnapshot{}, false)
	assertRows()
	for _, want := range []record.PullRequestSnapshot{{Known: true, Repo: "acme/widgets", Number: 42}, {Known: true}} {
		if _, err := st.Pool().Exec(t.Context(), `update issues set children_wait_pull_known = $1, children_wait_pull_repo = $2,
			children_wait_pull_number = $3`, want.Known, want.Repo, want.Number); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set start_pull_known = $1, start_pull_repo = $2,
			start_pull_number = $3, start_first = true`, want.Known, want.Repo, want.Number); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(t.Context(), `update step_starts set given_pull_known = $1, given_pull_repo = $2,
			given_pull_number = $3`, want.Known, want.Repo, want.Number); err != nil {
			t.Fatal(err)
		}
		assertSnapshots(want, true)
		assertRows()
	}
	back := wayBackOf(t, savedStartPullVersion, savedStartPullRelease)
	for range 2 {
		if err := runWayBack(t, st, back); err != nil {
			t.Fatalf("the way back: %v", err)
		}
		if got := rowsAsText(t, st, savedStartColumns); !reflect.DeepEqual(got, []string{"0"}) {
			t.Fatalf("snapshot columns after the way back = %v, want none", got)
		}
		if got := timesRecorded(t, st, savedStartPullVersion); got != 0 {
			t.Fatalf("version rows after the way back = %d, want none", got)
		}
		assertRows()
	}
	if got := migrateThrough(t, st, savedStartPullVersion); got != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", got)
	}
	assertSnapshots(record.PullRequestSnapshot{}, false)
	assertRows()
}
