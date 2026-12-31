package store

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestAnImportOwesItsUnreceiptedContinuationsInTheOrderItCapturedThem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	execAll(t, st, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, imported_at)
		values ('LEGION-1', 'LEGION', 'a14636ce-54a0-4696-a656-8022d6d9bc70', 1, '[]', '{"capture": "staged"}', now())`,
		`insert into task_workflow_continuations (issue, run, legacy, captured_at, request, receipt) values
		('LEGION-1', '00000000-0000-0000-0000-00000000000a', '{"capture": "kept", "claims": [{"token": "t-1", "session": "s-1"}]}',
			'2026-12-31 01:00:00+00', '{"attempt": {"id": "kept"}}', '{}'),
		('LEGION-1', '00000000-0000-0000-0000-00000000000c', '{"capture": "second", "claims": [{"token": "t-1", "session": "s-1"}]}',
			'2026-12-31 01:01:00+00', null, null),
		('LEGION-1', '00000000-0000-0000-0000-00000000000b', '{"capture": "first", "claims": [{"token": "t-1", "session": "s-1"}]}',
			'2026-12-31 01:01:00+00', '{"attempt": {"id": "first"}}', null),
		('LEGION-1', '00000000-0000-0000-0000-000000000001', '{"capture": "third", "claims": [{"token": "t-1", "session": "s-1"}]}',
			'2026-12-31 01:02:00+00', null, null)`)
	capture := func(raw json.RawMessage) string {
		t.Helper()
		var source struct{ Capture string }
		if err := json.Unmarshal(raw, &source); err != nil {
			t.Fatalf("decode the source %s: %v", raw, err)
		}
		return source.Capture
	}
	recovered := func() string {
		t.Helper()
		got := rowsAsText(t, st, `select coalesce(pending_run::text, 'none') from task_workflow_recovery where issue = 'LEGION-1'`)
		if len(got) != 1 {
			t.Fatalf("the recovery rows of LEGION-1 = %q, want one", got)
		}
		return got[0]
	}
	staged := func(run, source string) {
		t.Helper()
		stage, err := ReadTaskWorkflowImport(ctx, st.Pool(), "LEGION-1")
		if err != nil || stage.PendingRun != run || capture(stage.Legacy) != source || !stage.Imported {
			t.Fatalf("the staged import reads run %q with source %s (imported %t, %v), want run %q with the source %q",
				stage.PendingRun, stage.Legacy, stage.Imported, err, run, source)
		}
		if want := cmpOr(run, "none"); recovered() != want {
			t.Fatalf("the recovery view owes run %s, and the staged import reads run %q: the outbox's read of the view and the "+
				"import disagree on the continuation the import owes", recovered(), run)
		}
	}
	owed := func(want ...string) {
		t.Helper()
		stages, err := PendingTaskImportsForClaim(ctx, st.Pool(), "LEGION-1", claim.Token("t-1"), "s-1")
		if err != nil {
			t.Fatal(err)
		}
		var runs []string
		for _, stage := range stages {
			runs = append(runs, stage.PendingRun+" "+capture(stage.Legacy))
		}
		if !reflect.DeepEqual(runs, want) {
			t.Fatalf("the claim's owed imports = %q, want each continuation with no receipt in the import's order: %q", runs, want)
		}
		issues, err := st.PendingTaskWorkflowImports(ctx, "LEGION")
		if wantIssues := []string{"LEGION-1"}; err != nil || (len(want) == 0) != (len(issues) == 0) ||
			len(issues) != 0 && !reflect.DeepEqual(issues, wantIssues) {
			t.Fatalf("the issues owing an import = %q (%v), want LEGION-1 exactly while a continuation holds no receipt (%d owed)",
				issues, err, len(want))
		}
	}

	staged("00000000-0000-0000-0000-00000000000b", "first")
	owed("00000000-0000-0000-0000-00000000000b first", "00000000-0000-0000-0000-00000000000c second",
		"00000000-0000-0000-0000-000000000001 third")

	execAll(t, st, `update task_workflow_continuations set receipt = '{}' where run = '00000000-0000-0000-0000-00000000000b'`)
	staged("00000000-0000-0000-0000-00000000000c", "second")
	owed("00000000-0000-0000-0000-00000000000c second", "00000000-0000-0000-0000-000000000001 third")

	execAll(t, st, `update task_workflow_continuations set receipt = '{}' where issue = 'LEGION-1'`)
	staged("", "third")
	owed()
}

func cmpOr(value, otherwise string) string {
	if value == "" {
		return otherwise
	}
	return value
}
