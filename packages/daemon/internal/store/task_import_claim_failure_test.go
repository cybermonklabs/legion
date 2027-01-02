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

func TestLegacyImportKeepsAnAcknowledgedButUnconfirmedTaskQueued(t *testing.T) {
	t.Parallel()
	const issue, attempt, worker = "LEGION-72", "52c7bee3-d6ea-4c32-94b2-b37ecc09435d", "legion-legion-legion-72-tester"
	var source LegacyTaskSource
	err := json.Unmarshal([]byte(`{
		"runs":[{"kind":"step","task":"probe","role":"tester","generation":5,"place":2,"starts":2,"entry":7,"claim":"`+worker+`","run":"open","record":{"id":"`+attempt+`"}}],
		"claims":[{"token":"`+worker+`","role":"tester","state":"launching","session":"kept-conversation","generation":2}],
		"deliveries":[{"claim_token":"`+worker+`","delivery_id":"outbox:3","generation":5,"entry":7,"role":"tester","plan_task":"probe",
			"queued_at":"2026-12-01T00:00:00Z","delivered_at":"2026-12-01T00:00:01Z"}]
	}`), &source)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := source.QueuedTaskRuns(issue)
	if got := queued[attempt]; err != nil || got.ID != "outbox:3" || got.Claim != worker {
		t.Fatalf("queued attempt = %+v, %v; want the original delivery and claim", got, err)
	}
	live, err := source.LiveTaskLaunches(issue, 5, nil)
	if err != nil || len(live) != 0 {
		t.Fatalf("serving launches = %+v, %v; a transport acknowledgment does not give report authority", live, err)
	}
	given := LegacyTaskBinding{Run: attempt, Number: 2, Claim: worker, Session: "kept-conversation", Given: true}
	live, err = source.LiveTaskLaunches(issue, 5, []LegacyTaskBinding{given})
	if err != nil || len(live) != 1 || live[attempt] != given {
		t.Fatalf("serving launches = %+v, %v; the original completed binding still gives report authority", live, err)
	}
	given.Session = "superseded-conversation"
	live, err = source.LiveTaskLaunches(issue, 5, []LegacyTaskBinding{given})
	if err != nil || len(live) != 0 {
		t.Fatalf("serving launches = %+v, %v; a superseded binding gives no authority", live, err)
	}
}

func TestLegacyImportKeepsAStartHeldBeforeThePendingDelivery(t *testing.T) {
	t.Parallel()
	const issue, attempt, worker = "LEGION-72", "52c7bee3-d6ea-4c32-94b2-b37ecc09435d", "legion-legion-legion-72-tester"
	for _, tc := range []struct {
		name, start, want string
	}{
		{name: "the original start", start: `,"entry":7,"task":"Test these changes.","phase":"testing","planTask":"probe"`, want: "outbox:22"},
		{name: "an earlier entry", start: `,"entry":6,"task":"Test these changes.","phase":"testing","planTask":"probe"`},
		{name: "a different task", start: `,"entry":7,"task":"Test these changes.","phase":"testing","planTask":"another"`},
		{name: "a pause wake", start: `,"pause":1,"wakeKind":"pause"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var source LegacyTaskSource
			if err := json.Unmarshal([]byte(`{
				"runs":[{"kind":"step","task":"probe","role":"tester","generation":5,"place":2,"starts":2,"entry":7,"claim":"`+worker+`","run":"open","record":{"id":"`+attempt+`"}}],
				"claims":[{"token":"`+worker+`","role":"tester","state":"launching","session":"kept-conversation","generation":2,"serving_generation":5,"served_entry":6}],
				"outbox":[{"id":22,"kind":"supervise","issue":"`+issue+`","created_at":"2026-12-01T00:00:00Z",
					"payload":{"op":"start","tree":"`+issue+`","generation":5,"role":"tester","claim":"`+worker+`"`+tc.start+`}}]
			}`), &source); err != nil {
				t.Fatal(err)
			}
			queued, err := source.QueuedTaskRuns(issue)
			got := queued[attempt]
			if err != nil || got.ID != tc.want {
				t.Fatalf("retained delivery = %q, %v; want %q", got.ID, err, tc.want)
			}
			if tc.want != "" && (got.Claim != worker || got.Role != "tester" || got.Generation != 5 || got.Entry != 7 || got.PlanTask != "probe" || got.DeliveredAt != nil || got.ConfirmedAt != nil) {
				t.Fatalf("the outbox start changed identity or gained a receipt: %+v", got)
			}
		})
	}
}
