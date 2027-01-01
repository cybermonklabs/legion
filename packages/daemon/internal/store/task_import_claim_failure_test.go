package store

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

func TestTheStagedClaimsOfAnImportKeepTheCauseTheReleaseBeforeFailedThemFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-72', 'LEGION-72', 'LEGION', 'Pending import', 'testing', 1, 'in_progress', 'A', 1),
		        ('LEGION-73', 'LEGION-73', 'LEGION', 'Pending continuation', 'testing', 1, 'in_progress', 'B', 1),
		        ('LEGION-74', 'LEGION-74', 'LEGION', 'Frozen import', 'testing', 1, 'in_progress', 'C', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, failure_cause)
		 select 'legion-legion-' || lower(key) || '-tester', project, tree, key, 'tester', 1,
			'ses-captured', '', 'failed', 3, 0, 0, 0, 'launch_refused' from issues`,
		`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		 select key, project, gen_random_uuid(), 1, '[]', jsonb_build_object('claims', jsonb_build_array(
			jsonb_build_object('token', 'legion-legion-' || lower(key) || '-tester', 'session', 'ses-captured',
				'generation', 1, 'state', 'failed'),
			jsonb_build_object('token', 'legion-legion-' || lower(key) || '-tester', 'session', 'ses-stale',
				'generation', 1, 'state', 'failed'),
			jsonb_build_object('token', 'missing', 'session', 'ses-missing', 'generation', 1, 'state', 'failed'))),
			case when key <> 'LEGION-72' then '{}'::jsonb end, case when key = 'LEGION-73' then now() end
		 from issues`,
		`insert into task_workflow_continuations (issue, run, legacy)
		 select issue, 'a2c1d9e8-3b47-4f6a-8e5d-2c9b7f1a6e33', legacy from task_workflow_imports where issue = 'LEGION-73'`)

	causes := func(name string, body json.RawMessage, want []string) {
		t.Helper()
		var legacy LegacyTaskSource
		if err := json.Unmarshal(body, &legacy); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, claim := range legacy.Claims {
			got = append(got, claim.FailureCause)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s claim failure causes = %q, want %q", name, got, want)
		}
	}
	read := func(issue string) TaskWorkflowImportStage {
		t.Helper()
		stage, err := ReadTaskWorkflowImport(ctx, st.Pool(), issue)
		if err != nil || stage.ID == "" {
			t.Fatalf("read staged import of %s: %+v, %v", issue, stage, err)
		}
		return stage
	}
	want := []string{"launch_refused", "", ""}
	initial, continuation := read("LEGION-72"), read("LEGION-73")
	causes("pending import", initial.Legacy, want)
	causes("pending continuation", continuation.Legacy, want)
	causes("already frozen import", read("LEGION-74").Legacy, []string{"", "", ""})
	if _, err := KeepTaskWorkflowImport(ctx, st.Pool(), "LEGION-72", initial, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := KeepTaskContinuation(ctx, st.Pool(), "LEGION-73", continuation, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	execAll(t, st, `update claims set failure_cause = 'provider_error' where issue in ('LEGION-72', 'LEGION-73')`)
	causes("frozen import after its claim changed", read("LEGION-72").Legacy, want)
	causes("frozen continuation after its claim changed", read("LEGION-73").Legacy, want)
}
