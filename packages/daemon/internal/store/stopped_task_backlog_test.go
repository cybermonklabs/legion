package store

import (
	"slices"
	"testing"
	"time"
)

const dispatchBacklogVersion = 20261221073240
const legacyOwnerStopBacklogVersion = 20261221073241

// Migration 20261221073241 queues for Dispatch backlog only the stops of the current generation's
// tasks that their old owner made, in either form the owner's stop wrote its reason: the plain one
// (LEGION-201, LEGION-207) and the one that also ended a wait on open Dispatch children
// (LEGION-208), a stop before the task's first step (LEGION-209) among them. Every stopped task
// goes back to its place: running at a step (LEGION-201, 202, 204, 207, 208), waiting at no act
// with its issue at admitted (LEGION-209), or left where its generation is over (LEGION-206). The
// newest ended run at a stopped task's place becomes uncounted, so the boot repair opens its
// continuation with the same entry; an earlier run of that place (LEGION-202) and a run of an
// earlier generation (LEGION-206) keep their end.
func TestOnlyLegacyOwnerStopsAreQueuedForBacklogAtMigration(t *testing.T) {
	t.Parallel()
	const cut = legacyOwnerStopBacklogVersion
	st := emptyStore(t)
	migrateThrough(t, st, cut-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, held_from, hold_reason) values
		('LEGION-201', 'LEGION-201', 'LEGION', 'owner stopped work', 'held', 1, 'in_progress', 'A', 7, 'acme/widgets', 'acme/widgets', 'main', 'implementing', 'task-stopped'),
		('LEGION-202', 'LEGION-202', 'LEGION', 'step failed', 'held', 1, 'in_progress', 'B', 1, 'acme/widgets', 'acme/widgets', 'main', 'implementing', 'task-stopped'),
		('LEGION-203', 'LEGION-203', 'LEGION', 'closed', 'done', 1, 'done', 'C', 1, 'acme/widgets', 'acme/widgets', 'main', null, null),
		('LEGION-204', 'LEGION-204', 'LEGION', 'unavailable role', 'held', 1, 'in_progress', 'D', 1, 'acme/widgets', 'acme/widgets', 'main', 'implementing', 'task-stopped'),
		('LEGION-205', 'LEGION-205', 'LEGION', 'another hold', 'held', 1, 'in_progress', 'E', 1, 'acme/widgets', 'acme/widgets', 'main', 'implementing', 'escalated'),
		('LEGION-206', 'LEGION-206', 'LEGION', 'new generation', 'implementing', 2, 'in_progress', 'F', 1, 'acme/widgets', 'acme/widgets', 'main', null, null),
		('LEGION-207', 'LEGION-207', 'LEGION', 'two owner stops', 'implementing', 1, 'in_progress', 'G', 3, 'acme/widgets', 'acme/widgets', 'main', null, null),
		('LEGION-208', 'LEGION-208', 'LEGION', 'owner stopped a wait', 'held', 1, 'in_progress', 'H', 2, 'acme/widgets', 'acme/widgets', 'main', 'implementing', 'task-stopped'),
		('LEGION-209', 'LEGION-209', 'LEGION', 'owner stopped before the first step', 'held', 1, 'in_progress', 'I', 4, 'acme/widgets', 'acme/widgets', 'main', 'admitted', 'task-stopped')`)
	for _, key := range []string{"LEGION-201", "LEGION-202", "LEGION-204", "LEGION-206", "LEGION-208"} {
		execAll(t, st, planSQL(key, "a:stopped:step:1")...)
	}
	execAll(t, st, planSQL("LEGION-209", "a:stopped::0")...)
	execAll(t, st, planSQL("LEGION-203", "a:left:step:1")...)
	execAll(t, st, planSQL("LEGION-205", "a:held:step:1")...)
	execAll(t, st, planSQL("LEGION-207", "a:stopped:step:1", "b:stopped:step:1")...)
	execAll(t, st,
		`update plan_tasks set stopped_reason = 'task a of LEGION-201 was stopped by its owner' where issue = 'LEGION-201'`,
		`update plan_tasks set stopped_reason = 'step 1 (tester) failed and no earlier step of the type implementation can take the work' where issue = 'LEGION-202'`,
		`update plan_tasks set stopped_reason = 'task a of LEGION-203 was stopped by its owner' where issue = 'LEGION-203'`,
		`update plan_tasks set stopped_reason = 'step 1 names the role formatter, which the deployment no longer defines' where issue = 'LEGION-204'`,
		`update plan_tasks set hold_reason = 'escalated' where issue = 'LEGION-205'`,
		`update plan_tasks set stopped_reason = 'task a of LEGION-206 was stopped by its owner' where issue = 'LEGION-206'`,
		`update plan_tasks set stopped_reason = 'task a of LEGION-208 was stopped by its owner, which ends the wait of its start of implementing `+
			`on the open Dispatch children of LEGION-208 and starts no other task in its place' where issue = 'LEGION-208'`,
		`update plan_tasks set stopped_reason = 'task a of LEGION-209 was stopped by its owner' where issue = 'LEGION-209'`,
		// LEGION-202's failed step ran twice at its place; LEGION-206's task ran in the generation
		// before its issue's current one.
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role) values
			('LEGION-202', 1, 'a', 'step', 1, 1, 'legion-legion-legion-202-tester', '2026-12-20T00:00:00Z', 'ended', 1, 'legion/LEGION-202', 'tester'),
			('LEGION-202', 1, 'a', 'step', 1, 2, 'legion-legion-legion-202-tester', '2026-12-20T01:00:00Z', 'ended', 2, 'legion/LEGION-202', 'tester'),
			('LEGION-206', 1, 'a', 'step', 1, 1, 'legion-legion-legion-206-implementer', '2026-12-20T00:00:00Z', 'ended', 1, 'legion/LEGION-206', 'implementer')`,
		`insert into slots (issue, index, admitted_at) values ('LEGION-205', 3, now())`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('supervise', 'LEGION-201', '{"op":"step_stop","tree":"LEGION-201","role":"implementer","generation":1}', 0, now(), ''),
			('notice', 'LEGION-201', '{"kind":"task-stopped","role":"implementer","stoppedBy":"legion-legion-legion-201-architect"}', 0, now(), ''),
			('controller_notice', 'LEGION-202', '{"kind":"task-stopped","role":"tester"}', 0, now(), ''),
			('supervise', 'LEGION-205', '{"op":"end_session","tree":"LEGION-205","role":"implementer","generation":1}', 0, now(), ''),
			('notice', 'LEGION-205', '{"kind":"phase-finished","role":"implementer"}', 0, now(), '')`,
		// LEGION-207's two tasks each ran before their owner stopped them. Its hold and its last
		// movement are no times of either stop: an older hold, and the apply of a later todo.
		`update plan_tasks set stopped_reason = 'task ' || task || ' of LEGION-207 was stopped by its owner' where issue = 'LEGION-207'`,
		`update issue_plans set given_at = '2026-12-19T00:00:00Z' where issue = 'LEGION-207'`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role) values
			('LEGION-207', 1, 'a', 'step', 1, 1, 'legion-legion-legion-207-implementer', '2026-12-20T01:00:00Z', 'ended', 1, 'legion/LEGION-207', 'implementer'),
			('LEGION-207', 1, 'b', 'step', 1, 1, 'legion-legion-legion-207-implementer', '2026-12-20T02:00:00Z', 'ended', 2, 'legion/LEGION-207', 'implementer')`,
		`insert into issue_holds (issue, held_at) values ('LEGION-207', '2026-12-19T12:00:00Z')`,
		`update issues set moved_at = '2026-12-20T06:00:00Z' where key = 'LEGION-207'`)
	if applied := migrateThrough(t, st, cut); applied != 1 {
		t.Fatalf("first migration run applied %d migrations, want 1", applied)
	}
	const queueRows = `select issue || ' ' || generation::text from stopped_task_backlogs order by issue`
	if got, want := rowsAsText(t, st, queueRows), []string{"LEGION-201 1", "LEGION-207 1", "LEGION-208 1", "LEGION-209 1"}; !slices.Equal(got, want) {
		t.Fatalf("the conversion queue = %q, want %q: only the owner stops in the current generation qualify, in either form of the owner's reason, one row for each issue", got, want)
	}
	const fences = `select b.issue || ' ' || (b.stopped_no_earlier_than = coalesce(r.started, p.given))::text
		from stopped_task_backlogs b
		join lateral (select min(given_at) as given from issue_plans where issue = b.issue and generation = b.generation) p on true
		left join lateral (select max(started_at) as started from step_starts where issue = b.issue and generation = b.generation) r on true
		order by b.issue`
	if got, want := rowsAsText(t, st, fences), []string{"LEGION-201 true", "LEGION-207 true", "LEGION-208 true", "LEGION-209 true"}; !slices.Equal(got, want) {
		t.Fatalf("the conversion queue's stop times = %q, want %q: the latest run start of an owner-stopped task, else its generation's first plan, never the issue's hold or its last movement", got, want)
	}
	var fence time.Time
	if err := st.Pool().QueryRow(t.Context(), `select stopped_no_earlier_than from stopped_task_backlogs where issue = 'LEGION-207'`).Scan(&fence); err != nil ||
		!fence.Equal(time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("LEGION-207's stop time = %s, %v; want 2026-12-20T02:00:00Z, the later of its two stopped tasks' run starts", fence, err)
	}
	const queueDisposition = `select issue || ' ' || coalesce(refused_at::text, '-') || ' ' || coalesce(refusal, '-') || ' ' ||
		coalesce(told_at::text, '-') from stopped_task_backlogs order by issue`
	if got, want := rowsAsText(t, st, queueDisposition), []string{"LEGION-201 - - -", "LEGION-207 - - -", "LEGION-208 - - -", "LEGION-209 - - -"}; !slices.Equal(got, want) {
		t.Fatalf("the conversion queue's refusal record = %q, want %q: the migration queues a conversion no boot has tried", got, want)
	}
	if _, err := st.Pool().Exec(t.Context(), `update stopped_task_backlogs set told_at = now() where issue = 'LEGION-201'`); !refusedBy(err, "23514", "stopped_task_backlogs_told_check") {
		t.Fatalf("telling a conversion no refusal was recorded for = %v, want the table's check to refuse it", err)
	}
	const queueIDs = `select write_id::text from stopped_task_backlogs order by issue`
	queued := rowsAsText(t, st, queueIDs)
	if applied := migrateThrough(t, st, cut); applied != 0 {
		t.Fatalf("second migration run applied %d migrations, want 0", applied)
	}
	if got := rowsAsText(t, st, queueIDs); !slices.Equal(got, queued) {
		t.Fatalf("the conversion queue after the second migration run = %q, want the same write identity %q", got, queued)
	}

	for _, tc := range []struct {
		issue, wantState string
		wantPosition     int
	}{
		{"LEGION-201", "running", 1},
		{"LEGION-202", "running", 1},
		{"LEGION-203", "left", 1},
		{"LEGION-204", "running", 1},
		{"LEGION-205", "held", 1},
		{"LEGION-206", "left", 1},
		{"LEGION-207", "running", 1},
		{"LEGION-208", "running", 1},
		{"LEGION-209", "waiting", 0},
	} {
		var state string
		var position int
		if err := st.Pool().QueryRow(t.Context(), `select state, position from plan_tasks where issue = $1 and task = 'a'`, tc.issue).Scan(&state, &position); err != nil {
			t.Fatal(err)
		}
		if state != tc.wantState || position != tc.wantPosition {
			t.Errorf("%s after migration: state %q at position %d, want %q at position %d", tc.issue, state, position, tc.wantState, tc.wantPosition)
		}
	}
	if got, want := rowsAsText(t, st, `select key || ' ' || phase || ' ' || status || ' ' || coalesce(held_from, '-') || ' ' || coalesce(hold_reason, '-')
		from issues order by key`), []string{
		"LEGION-201 implementing in_progress - -", "LEGION-202 implementing in_progress - -",
		"LEGION-203 done done - -", "LEGION-204 implementing in_progress - -",
		"LEGION-205 held in_progress implementing escalated", "LEGION-206 implementing in_progress - -",
		"LEGION-207 implementing in_progress - -", "LEGION-208 implementing in_progress - -",
		"LEGION-209 admitted in_progress - -",
	}; !slices.Equal(got, want) {
		t.Fatalf("issues after migration = %q, want %q: only retired stop holds are cleared; Dispatch status stays unchanged", got, want)
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || generation::text || ' ' || task || ' ' || starts::text || ' ' || run
		from step_starts order by issue, task, starts`), []string{
		"LEGION-202 1 a 1 ended", "LEGION-202 1 a 2 uncounted", "LEGION-206 1 a 1 ended",
		"LEGION-207 1 a 1 uncounted", "LEGION-207 1 b 1 uncounted",
	}; !slices.Equal(got, want) {
		t.Fatalf("the step runs after migration = %q, want %q: only the newest ended run at a stopped task's place of its issue's generation is uncounted", got, want)
	}
	if got, want := rowsAsText(t, st, `select s.issue || ' ' || s.index::text || ' ' || t.hold_reason
		from slots s join plan_tasks t on t.issue = s.issue and t.generation = 1`), []string{"LEGION-205 3 escalated"}; !slices.Equal(got, want) {
		t.Fatalf("the held task and its slot after migration = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select kind || ' ' || issue || ' ' || coalesce(payload->>'op', payload->>'kind') from outbox order by id`),
		[]string{"supervise LEGION-205 end_session", "notice LEGION-205 phase-finished"}; !slices.Equal(got, want) {
		t.Fatalf("the outbox after migration = %q, want %q: only obsolete stop rows go", got, want)
	}
	if shape := columnShape(t, st, "plan_tasks", "stopped_reason"); shape != "" {
		t.Fatalf("plan_tasks.stopped_reason after migration = %q, want it dropped", shape)
	}
	if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set state = 'stopped' where issue = 'LEGION-201' and task = 'a'`); !refusedBy(err, "23514", "plan_tasks_state_check") {
		t.Fatalf("writing the retired task state after migration = %v, want plan_tasks_state_check to refuse it", err)
	}
}

func TestTheDispatchBacklogWayBackDropsOnlyItsStateAndRows(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, dispatchBacklogVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, parent, phase, generation, status, dispatch_status, rank, last_dispatch_seq,
			ancestor_in_backlog, backlog_at, backlog_stopped) values
			('LEGION-208', 'LEGION-208', 'LEGION', 'backlogged root', null, 'implementing', 1, 'backlog', 'backlog', 'A', 4, false, now(), true),
			('LEGION-209', 'LEGION-208', 'LEGION', 'stopped child', 'LEGION-208', 'implementing', 1, 'in_progress', 'in_progress', 'B', 1, true, now(), false)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('backlog_stop', 'LEGION-209', jsonb_build_object('tree', 'LEGION-208', 'generation', 1, 'at', now()), 0, now(), ''),
			('supervise', 'LEGION-209', '{"op":"start","tree":"LEGION-208","role":"implementer","generation":1}', 0, now(), '')`)
	const rows = `select kind from outbox order by id`
	if got, want := rowsAsText(t, st, rows), []string{"backlog_stop", "supervise"}; !slices.Equal(got, want) {
		t.Fatalf("outbox before the way back = %q, want %q", got, want)
	}

	block := wayBackOf(t, dispatchBacklogVersion, "the release that stops an issue tree in Dispatch backlog")
	for run := range 2 {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatalf("run the backlog way back (attempt %d): %v", run+1, err)
		}
	}
	for _, column := range []string{"ancestor_in_backlog", "backlog_at", "backlog_stopped"} {
		if shape := columnShape(t, st, "issues", column); shape != "" {
			t.Errorf("issues.%s after the way back = %q, want it dropped", column, shape)
		}
	}
	if got, want := rowsAsText(t, st, rows), []string{"supervise"}; !slices.Equal(got, want) {
		t.Errorf("outbox after the way back = %q, want %q: the ordinary start is still owed", got, want)
	}
	if applied := migrateThrough(t, st, dispatchBacklogVersion); applied != 1 {
		t.Fatalf("roll forward applied %d migrations, want the backlog columns' migration again", applied)
	}
	if got, want := rowsAsText(t, st, `select key || ' ' || status || ' ' || dispatch_status || ' ' || ancestor_in_backlog::text
		|| ' ' || (backlog_at is null)::text || ' ' || backlog_stopped::text from issues order by key`),
		[]string{"LEGION-208 backlog backlog false true false", "LEGION-209 in_progress in_progress false true false"}; !slices.Equal(got, want) {
		t.Errorf("the issue at roll-forward = %q, want %q: Dispatch status remains and the local stop episode is gone", got, want)
	}
}

// The way back of migration 20261221073241 gives the release before the shape it reads: the
// conversion queue goes with every row, an untried one (LEGION-301) and one whose refusal the
// operator was told of (LEGION-304); plan_tasks.stopped_reason and the stopped state come back, so
// does a stopped task whose place was lost (hold_origin_unknown); and a claim failed for an
// unavailable role reads launch_refused, the cause the release before knows for it, while every
// other cause stays. Run twice, it leaves the same. When this release rolls forward, the owner's
// stop the release before wrote in between (LEGION-302) is queued again, untried and fenced at its
// run's start, and the automatic stop at no act (LEGION-303) waits there with its issue admitted.
func TestTheLegacyOwnerStopWayBackRestoresWhatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, legacyOwnerStopBacklogVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-301', 'LEGION-301', 'LEGION', 'queued conversion', 'implementing', 1, 'in_progress', 'A', 3),
			('LEGION-304', 'LEGION-304', 'LEGION', 'refused conversion', 'implementing', 1, 'in_progress', 'D', 5)`,
		`insert into stopped_task_backlogs (issue, generation, observed_seq, stopped_no_earlier_than, refused_at, refusal, told_at) values
			('LEGION-301', 1, 3, now(), null, null, null),
			('LEGION-304', 1, 5, now(), now(), 'FORBIDDEN: the project controller may not move LEGION-304', now())`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures,
			prompt_failures, prompt_retires, uncertain_streak, failure, failure_cause) values
			('legion-legion-legion-301-reviewer', 'legion', 'LEGION-301', 'LEGION-301', 'reviewer', 1, '', '', 'failed', 0, 0, 0, 0,
				'the reviewer role has no configured model', 'role_unavailable'),
			('legion-legion-legion-301-tester', 'legion', 'LEGION-301', 'LEGION-301', 'tester', 1, '', '', 'failed', 0, 0, 0, 0,
				'a provider error that cannot clear ended this claim''s turn: overloaded', 'provider_error')`)

	block := wayBackOf(t, legacyOwnerStopBacklogVersion, "the release that converts legacy stopped tasks")
	for run := range 2 {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatalf("run the legacy stop way back (attempt %d): %v", run+1, err)
		}
	}
	const causes = `select token || ' ' || failure_cause from claims order by token`
	wantCauses := []string{"legion-legion-legion-301-reviewer launch_refused", "legion-legion-legion-301-tester provider_error"}
	if got := rowsAsText(t, st, causes); !slices.Equal(got, wantCauses) {
		t.Errorf("the claim causes after the way back = %q, want %q: only role_unavailable reads launch_refused", got, wantCauses)
	}
	if got := rowsAsText(t, st, `select coalesce(to_regclass('stopped_task_backlogs')::text, '-')`); !slices.Equal(got, []string{"-"}) {
		t.Errorf("stopped_task_backlogs after the way back = %q, want it dropped with its untried and its refused rows", got)
	}
	if shape := columnShape(t, st, "plan_tasks", "stopped_reason"); shape == "" {
		t.Errorf("plan_tasks.stopped_reason is absent after the way back, want it restored for the release before")
	}

	// The release before writes in between: its owner's stop of a task that ran, and an automatic
	// stop at no act whose place was lost.
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, held_from, hold_reason) values
		('LEGION-302', 'LEGION-302', 'LEGION', 'stopped after the way back', 'held', 1, 'in_progress', 'B', 4, 'acme/widgets', 'acme/widgets', 'main', 'implementing', 'task-stopped'),
		('LEGION-303', 'LEGION-303', 'LEGION', 'lost place after the way back', 'held', 1, 'in_progress', 'C', 1, 'acme/widgets', 'acme/widgets', 'main', 'admitted', 'task-stopped')`)
	execAll(t, st, planSQL("LEGION-302", "a:stopped:step:1")...)
	execAll(t, st, planSQL("LEGION-303", "a:stopped::0")...)
	execAll(t, st,
		`update plan_tasks set stopped_reason = 'task a of LEGION-302 was stopped by its owner' where issue = 'LEGION-302'`,
		`update issue_plans set given_at = '2026-12-19T00:00:00Z' where issue = 'LEGION-302'`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role) values
			('LEGION-302', 1, 'a', 'step', 1, 1, 'legion-legion-legion-302-implementer', '2026-12-20T03:00:00Z', 'ended', 1, 'legion/LEGION-302', 'implementer')`)
	if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set hold_origin_unknown = true,
		stopped_reason = 'step 1 names the role formatter, which the deployment no longer defines' where issue = 'LEGION-303'`); err != nil {
		t.Fatalf("writing a stopped task whose place was lost after the way back = %v, want plan_tasks_hold_origin_unknown_check to admit it as the release before does", err)
	}

	if applied := migrateThrough(t, st, legacyOwnerStopBacklogVersion); applied != 1 {
		t.Fatalf("roll forward applied %d migrations, want the legacy stop migration again", applied)
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || generation::text || ' ' || coalesce(refused_at::text, '-') || ' ' ||
		coalesce(refusal, '-') || ' ' || coalesce(told_at::text, '-') from stopped_task_backlogs order by issue`), []string{"LEGION-302 1 - - -"}; !slices.Equal(got, want) {
		t.Errorf("the conversion queue at roll-forward = %q, want %q: the owner's stop written after the way back is queued again, untried", got, want)
	}
	var fence time.Time
	if err := st.Pool().QueryRow(t.Context(), `select stopped_no_earlier_than from stopped_task_backlogs where issue = 'LEGION-302'`).Scan(&fence); err != nil ||
		!fence.Equal(time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("LEGION-302's stop time at roll-forward = %s, %v; want 2026-12-20T03:00:00Z, its stopped task's run start", fence, err)
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || state || ' ' || position::text || ' ' || hold_origin_unknown::text from plan_tasks order by issue`),
		[]string{"LEGION-302 running 1 false", "LEGION-303 waiting 0 false"}; !slices.Equal(got, want) {
		t.Errorf("the tasks at roll-forward = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select key || ' ' || phase || ' ' || coalesce(hold_reason, '-') from issues order by key`),
		[]string{"LEGION-301 implementing -", "LEGION-302 implementing -", "LEGION-303 admitted -", "LEGION-304 implementing -"}; !slices.Equal(got, want) {
		t.Errorf("the issues at roll-forward = %q, want %q: only the retired stop holds are cleared", got, want)
	}
	if got := rowsAsText(t, st, causes); !slices.Equal(got, wantCauses) {
		t.Errorf("the claim causes at roll-forward = %q, want %q: the roll forward rewrites no cause", got, wantCauses)
	}
}
