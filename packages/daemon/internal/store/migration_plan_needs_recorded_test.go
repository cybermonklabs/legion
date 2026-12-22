package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The upgrade marks once each plan version in force stored before intake recorded needs: two or
// more task rows of its generation, every needs array empty (LEGION-208). A plan with a recorded
// need (LEGION-209, held for plan-sinks by an older copy) is not marked and its hold ends, back at
// the phase it came from; an escalated hold (LEGION-210) stands. A version registered after the
// upgrade is not marked, so the plan it puts in force is no longer held.
//
// The fault it catches is a missing mark, under which a stored plan whose needs were never recorded
// would be read as several independent tasks that each merge (its control: no migration of that
// name, which the first assertion names), and a mark on a plan with recorded needs or on a later
// version (the second and last assertions).
func TestTheMergeCutoverHoldsOnlyPlansWhoseNeedsWereNotRecorded(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return strings.HasSuffix(m.Name, "_plan_needs_recorded.up.sql") })
	if at < 0 {
		t.Fatal("missing plan-needs migration: the stored owner plan with no recorded needs would be treated as independent merges")
	}
	m := all[at]
	st := emptyStore(t)
	migrateThrough(t, st, m.Version-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank, last_dispatch_seq) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'old owner plan, no needs recorded', 'held', 'implementing', 'plan-sinks', 1, 'in_progress', 'A', 1),
		('LEGION-209', 'LEGION-209', 'LEGION', 'old owner plan, several sinks but recorded needs', 'held', 'implementing', 'plan-sinks', 1, 'in_progress', 'B', 1),
		('LEGION-210', 'LEGION-210', 'LEGION', 'old plan with one task', 'held', 'implementing', 'escalated', 1, 'in_progress', 'C', 1)`)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
		('LEGION-208', 1, 1, 'owner', 'plan-a', 'owner', now()),
		('LEGION-209', 1, 1, 'owner', 'plan-b', 'owner', now()),
		('LEGION-210', 1, 1, 'owner', 'plan-c', 'owner', now())`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, needs) values
		('LEGION-208', 1, 'a', 1, 'A', 'waiting', '{}'),
		('LEGION-208', 1, 'b', 1, 'B', 'waiting', '{}'),
		('LEGION-209', 1, 'a', 1, 'A', 'waiting', '{}'),
		('LEGION-209', 1, 'b', 1, 'B', 'waiting', '{}'),
		('LEGION-209', 1, 'c', 1, 'C', 'waiting', '{a}'),
		('LEGION-210', 1, 'a', 1, 'A', 'waiting', '{}')`)
	if got := migrateThrough(t, st, m.Version); got != 1 {
		t.Fatalf("upgrade through %s ran %d migrations, want that migration alone", m.Name, got)
	}
	const marked = `select concat_ws('/', issue, generation, version) from issue_plans where needs_unrecorded order by issue, generation, version`
	if got := rowsAsText(t, st, marked); !slices.Equal(got, []string{"LEGION-208/1/1"}) {
		t.Fatalf("the upgrade marked %q; want just the old plan whose needs were never recorded", got)
	}
	if got := rowsAsText(t, st, `select concat_ws('/', phase, hold_reason) from issues where key in ('LEGION-209', 'LEGION-210') order by key`); !slices.Equal(got, []string{"implementing", "held/escalated"}) {
		t.Fatalf("the other issues stand %q; want the sink-count hold released and the escalation untouched", got)
	}
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 2, 'owner', 'plan-a', 'later-owner', now())`)
	exec(`update plan_tasks set plan_version = 2 where issue = 'LEGION-208'`)
	if got := rowsAsText(t, st, marked); !slices.Equal(got, []string{"LEGION-208/1/1"}) {
		t.Fatalf("after a new registration of independent tasks the marks are %q; want only the imported version 1 marked", got)
	}
}
