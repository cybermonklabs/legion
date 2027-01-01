package store

import (
	"slices"
	"strings"
	"testing"
)

const taskImportClaimFailureCauseVersion = 20270101030743

// The staged source of an import whose payload is not frozen yet, and each continuation source, takes
// the cause the release before recorded for each of its claims; a source imported or with its payload
// kept stays as it was, and a claim the table no longer holds takes no cause. The way back takes the
// key out again.
func TestTheStagedClaimsOfAnImportKeepTheCauseTheReleaseBeforeFailedThemFor(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, taskImportClaimFailureCauseVersion-1)
	const legacy = `{"claims":[{"token":"legion-legion-legion-72-tester","state":"failed"},
		{"token":"legion-legion-legion-72-implementer","state":"queued"},{"token":"legion-legion-legion-72-gone","state":"failed"}]}`
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-72', 'LEGION-72', 'LEGION', 'Held at testing', 'testing', 1, 'in_progress', 'A', 1),
		        ('LEGION-73', 'LEGION-73', 'LEGION', 'Imported already', 'testing', 1, 'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, failure_cause)
		 values ('legion-legion-legion-72-tester', 'legion', 'LEGION-72', 'LEGION-72', 'tester', 1, 'ses-tester', '', 'failed', 3, 0, 0, 0, 'launch_refused'),
		        ('legion-legion-legion-72-implementer', 'legion', 'LEGION-72', 'LEGION-72', 'implementer', 1, 'ses-implementer', '', 'queued', 0, 0, 0, 0, '')`,
		`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		 values ('LEGION-72', 'LEGION', '3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab', 1, '[]', '`+legacy+`')`,
		`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
		 values ('LEGION-73', 'LEGION', '5d1e7f20-2c4b-4e8a-9b3d-6f0a1c2e3d4f', 1, '[]', '`+legacy+`', '{}', '{}', now())`,
		`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
		 values ('LEGION-74', 'LEGION', '7e2f8a31-4d5c-4f9b-8a1e-2b3c4d5e6f70', 1, '[]', '`+legacy+`', '{}')`,
		`insert into task_workflow_continuations (issue, run, legacy)
		 values ('LEGION-73', 'a2c1d9e8-3b47-4f6a-8e5d-2c9b7f1a6e33', '`+legacy+`')`)
	causes := func() []string {
		t.Helper()
		return rowsAsText(t, st, `select s.issue || ' ' || (x.e->>'token') || ' ' || coalesce(x.e->>'failure_cause', '(none)')
			from (select issue, legacy, 'import' as source from task_workflow_imports
			      union all select issue, legacy, 'continuation' from task_workflow_continuations) s,
			  jsonb_array_elements(s.legacy->'claims') with ordinality x(e, o)
			order by s.source desc, s.issue, x.o`)
	}
	applyVersion(t, st, taskImportClaimFailureCauseVersion)
	want := []string{
		"LEGION-72 legion-legion-legion-72-tester launch_refused",
		"LEGION-72 legion-legion-legion-72-implementer ",
		"LEGION-72 legion-legion-legion-72-gone (none)",
		"LEGION-73 legion-legion-legion-72-tester (none)",
		"LEGION-73 legion-legion-legion-72-implementer (none)",
		"LEGION-73 legion-legion-legion-72-gone (none)",
		"LEGION-74 legion-legion-legion-72-tester (none)",
		"LEGION-74 legion-legion-legion-72-implementer (none)",
		"LEGION-74 legion-legion-legion-72-gone (none)",
		"LEGION-73 legion-legion-legion-72-tester launch_refused",
		"LEGION-73 legion-legion-legion-72-implementer ",
		"LEGION-73 legion-legion-legion-72-gone (none)",
	}
	if got := causes(); !slices.Equal(got, want) {
		t.Fatalf("the staged claims after the migration are\n%q\nwant\n%q", got, want)
	}
	execAll(t, st, wayBackOf(t, taskImportClaimFailureCauseVersion, "the release that keeps each staged claim's failure cause"))
	var none []string
	for _, line := range want {
		none = append(none, line[:strings.LastIndexByte(line, ' ')]+" (none)")
	}
	if got := causes(); !slices.Equal(got, none) {
		t.Fatalf("the staged claims after the way back are\n%q\nwant\n%q", got, none)
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, taskImportClaimFailureCauseVersion); len(got) != 0 {
		t.Fatalf("the way back left the version %v recorded", got)
	}
}
