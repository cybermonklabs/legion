package store

import (
	"reflect"
	"strings"
	"testing"
)

func TestMainFailureDefectMigrationAndWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261221061952
	before := emptyStore(t)
	migrateThrough(t, before, version-1)
	if got := columnShape(t, before, "phases", "main_failure_defect_id"); got != "" {
		t.Fatalf("before migration the marker exists: %s", got)
	}
	beforeShape := schemaShape(t, before)

	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, doneByChecksIssue("LEGION-208", "LEGION-208", "testing", "in_progress", 7, 7),
		`insert into phases (issue, role, claim, handoff_commit, verdict)
		 values ('LEGION-208', 'tester', '', '', '')`,
		`insert into defects (issue, generation, kind, text, role, head, reported_at)
		 values ('LEGION-208', 7, 'defect', 'the failure', 'tester', '0123456789abcdef0123456789abcdef01234567', now())`)
	migrateThrough(t, st, version)
	if got := rowsAsText(t, st, `select handoff_key || ':' || coalesce(main_failure_defect_id, 0)::text || ':' ||
		main_failure_generation::text || ':' || main_failure_entry::text || ':' || main_failure_attempt::text || ':' ||
		main_failure_task || ':' || main_failure_place::text || ':' || main_failure_no_run::text from phases where issue='LEGION-208'`); !reflect.DeepEqual(got, []string{":0:0:0:0::0:false"}) {
		t.Fatalf("the existing phase's marker = %q, want no defect and no source", got)
	}
	if _, err := st.Pool().Exec(t.Context(), `update phases set main_failure_defect_id = 9223372036854775807 where issue = 'LEGION-208'`); err == nil || !strings.Contains(err.Error(), "23503") {
		t.Fatalf("linking a nonexistent defect = %v, want foreign-key refusal 23503", err)
	}
	execAll(t, st, `update phases set main_failure_defect_id = (select id from defects where issue='LEGION-208') where issue='LEGION-208'`,
		`delete from defects where issue='LEGION-208'`)
	if got := rowsAsText(t, st, `select coalesce(main_failure_defect_id, 0)::text from phases where issue='LEGION-208'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("marker after defect deletion = %q, want none", got)
	}
	afterShape := schemaShape(t, st)
	for range 2 {
		execAll(t, st, wayBackOf(t, version, "the defect-backed failure marker"))
	}
	if got := schemaShape(t, st); !reflect.DeepEqual(got, beforeShape) {
		extra, missing := shapeDiff(got, beforeShape)
		t.Fatalf("way back changed the prior schema: extra %q; missing %q", extra, missing)
	}
	migrateThrough(t, st, version)
	if got := schemaShape(t, st); !reflect.DeepEqual(got, afterShape) {
		extra, missing := shapeDiff(got, afterShape)
		t.Fatalf("roll forward changed the new schema: extra %q; missing %q", extra, missing)
	}
}
