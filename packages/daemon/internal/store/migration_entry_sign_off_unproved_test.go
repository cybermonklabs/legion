package store

import (
	"slices"
	"strings"
	"testing"
)

func TestTheEntrySignOffMigrationPreservesAnEarlierSavedStart(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, entrySignOffUnprovedVersion-1)
	const columns = `select count(*)::text from information_schema.columns
		where table_name = 'plan_tasks' and column_name = 'start_sign_off_unproved'`
	if got := rowsAsText(t, st, columns); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("before migration: unproved reason columns = %v, want [0]", got)
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch) values
		('LEGION-901', 'LEGION-901', 'LEGION', 'waits', 'merging', 1, 'testing', 'A', 1, 'acme/widgets', 'acme/widgets', 'main')`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-901', 1, 1, 'owner', 'plan-901', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, needs,
			step_wait, step_wait_since, start_after_sign_off) values ('LEGION-901', 1, 'm', 1, 'M', 'running', 'merge', 0, '{}', 'agent', now(), true)`)
	applyVersion(t, st, entrySignOffUnprovedVersion)
	if got := rowsAsText(t, st, `select start_after_sign_off || '/' || (start_sign_off_unproved is null)
		from plan_tasks where issue = 'LEGION-901' and generation = 1 and task = 'm'`); !slices.Equal(got, []string{"true/true"}) {
		t.Fatalf("migrated credit and NULL reason = %v, want [true/true]", got)
	}
	conn := openWayBackConn(t, st)
	execAll(t, st, `update plan_tasks set start_sign_off_unproved = 'old evidence is ambiguous' where task = 'm'`)
	if _, err := conn.run(t, wayBackOf(t, entrySignOffUnprovedVersion, "entry sign-off"), ""); err == nil ||
		!strings.Contains(err.Error(), "saved merger starts still carry unproved sign-off reasons") {
		t.Fatalf("way back with a pending reason returned %v, want the specific refusal", err)
	}
	if got := rowsAsText(t, st, `select start_sign_off_unproved from plan_tasks where task = 'm'`); !slices.Equal(got, []string{"old evidence is ambiguous"}) {
		t.Fatalf("refused way back left reasons %v, want the original reason", got)
	}
	execAll(t, st, `update plan_tasks set start_sign_off_unproved = null where task = 'm'`)
	runTheWaysBack(t, conn, entrySignOffUnprovedVersion-1, entrySignOffUnprovedVersion)
	if got := rowsAsText(t, st, columns); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("after way back: unproved reason columns = %v, want [0]", got)
	}
	if got := rowsAsText(t, st, `select start_after_sign_off::text from plan_tasks
		where issue = 'LEGION-901' and generation = 1 and task = 'm'`); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("proved credit after way back = %v, want [true]", got)
	}
}
