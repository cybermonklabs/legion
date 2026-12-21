package store

import "testing"

func TestOnlyLegacyOwnerStopsAreQueuedForBacklogAtMigration(t *testing.T) {
	t.Parallel()
	const cut = 20261221073241
	st := emptyStore(t)
	migrateThrough(t, st, cut-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch) values
		('LEGION-201', 'LEGION-201', 'LEGION', 'owner stopped work', 'implementing', 1, 'in_progress', 'A', 1, 'acme/widgets', 'acme/widgets', 'main'),
		('LEGION-202', 'LEGION-202', 'LEGION', 'step failed', 'implementing', 1, 'in_progress', 'B', 1, 'acme/widgets', 'acme/widgets', 'main'),
		('LEGION-203', 'LEGION-203', 'LEGION', 'closed', 'done', 1, 'done', 'C', 1, 'acme/widgets', 'acme/widgets', 'main'),
		('LEGION-204', 'LEGION-204', 'LEGION', 'unavailable role', 'implementing', 1, 'in_progress', 'D', 1, 'acme/widgets', 'acme/widgets', 'main')`)
	for _, key := range []string{"LEGION-201", "LEGION-202", "LEGION-204"} {
		execAll(t, st, planSQL(key, "a:stopped:step:1")...)
	}
	execAll(t, st, planSQL("LEGION-203", "a:left:step:1")...)
	execAll(t, st,
		`update plan_tasks set stopped_reason = 'task a of LEGION-201 was stopped by its owner' where issue = 'LEGION-201'`,
		`update plan_tasks set stopped_reason = 'step 1 (tester) failed and no earlier step of the type implementation can take the work' where issue = 'LEGION-202'`,
		`update plan_tasks set stopped_reason = 'task a of LEGION-203 was stopped by its owner' where issue = 'LEGION-203'`,
		`update plan_tasks set stopped_reason = 'step 1 names the role formatter, which the deployment no longer defines' where issue = 'LEGION-204'`)
	migrateThrough(t, st, cut)

	for _, tc := range []struct {
		issue, wantState string
		queued           bool
	}{
		{"LEGION-201", "running", true},
		{"LEGION-202", "running", false},
		{"LEGION-203", "left", false},
		{"LEGION-204", "running", false},
	} {
		var state string
		var position int
		if err := st.Pool().QueryRow(t.Context(), `select state, position from plan_tasks where issue = $1 and task = 'a'`, tc.issue).Scan(&state, &position); err != nil {
			t.Fatal(err)
		}
		if state != tc.wantState || position != 1 {
			t.Errorf("%s after migration: state %q at position %d, want %q at position 1", tc.issue, state, position, tc.wantState)
		}

		var queued bool
		if err := st.Pool().QueryRow(t.Context(), `select exists(select 1 from stopped_task_backlogs where issue = $1)`, tc.issue).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if queued != tc.queued {
			t.Errorf("%s queued for backlog = %t, want %t", tc.issue, queued, tc.queued)
		}
	}
}
