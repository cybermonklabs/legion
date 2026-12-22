package store

import (
	"slices"
	"testing"
)

func TestAttestationReturnPlaceRollsBackWithoutLosingReports(t *testing.T) {
	t.Parallel()
	const version = 20261222042114
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-1', 1, 1, 'owner', 'plan-md', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		 values ('LEGION-1', 1, 'a', 1, 'Work', 'waiting'), ('LEGION-1', 1, 'c', 1, 'Check', 'waiting')`,
		`insert into task_attestations (issue, generation, task, attester, position, entry, attempt,
		 source_head, read_head, verdict, report)
		 values ('LEGION-1', 1, 'a', 'c', 1, 2, 3, 'source', 'read', 'fail', 'rework report')`)
	if got := columnShape(t, st, "task_attestations", "return_to"); got != "" {
		t.Fatalf("before upgrade the return place has shape %q, want no column", got)
	}
	if n := migrateThrough(t, st, version); n != 1 {
		t.Fatalf("upgrade applied %d migrations, want one", n)
	}
	const place = `select return_to::text from task_attestations`
	if got := rowsAsText(t, st, place); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("earlier report's return place = %q, want unset (0)", got)
	}
	execAll(t, st, `update task_attestations set return_to = 2`)
	if got := rowsAsText(t, st, place); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("stored return place = %q, want 2 before rollback", got)
	}
	back := wayBackOf(t, version, "the release that keeps the selected return place")
	execAll(t, st, back, back)
	if got := columnShape(t, st, "task_attestations", "return_to"); got != "" {
		t.Fatalf("after rollback the return place has shape %q, want no column", got)
	}
	const report = `select source_head || ' ' || read_head || ' ' || verdict || ' ' || report from task_attestations`
	if got := rowsAsText(t, st, report); !slices.Equal(got, []string{"source read fail rework report"}) {
		t.Fatalf("after rollback the attestation = %q, want the unchanged failed report", got)
	}
	if n := migrateThrough(t, st, version); n != 1 {
		t.Fatalf("roll forward applied %d migrations, want one", n)
	}
	if got := rowsAsText(t, st, place); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("after roll forward the return place = %q, want unset (0)", got)
	}
}
