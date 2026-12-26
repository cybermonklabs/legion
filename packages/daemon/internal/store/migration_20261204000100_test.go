package store

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const taskHeldVersion = 20261204000100

const taskHeldRelease = "the release that holds a task where it stands"

var taskHeldAddedFields = []string{"PlanTask"}

var claimReadVersions = []int{claimProcessLifetimeVersion, stepRunWaitsVersion, 20261210175931, 20261211074433, 20261211130303, claimPodReplacementHoldVersion,
	deliveryShimRecordVersion, claimStartObligationVersion, claimWakePlaceVersion, claimAnsweredModelVersion, backgroundSinceVersion, workerPromptReasonVersion,
	terminalCapabilityHashVersion, deliveryPluginContractFloorVersion, claimsOverVersion, endKeptTaskVersion,
	claimsReleaseStoppedVersion, deliveryAnsweredFailuresVersion, startPluginContractFloorVersion,
	launchFromVersion, startFenceVersion}

func decodeWithout(payload []byte, shape any, added []string) error {
	of := reflect.TypeOf(shape)
	var fields []reflect.StructField
	for i := range of.NumField() {
		if field := of.Field(i); !slices.Contains(added, field.Name) {
			fields = append(fields, field)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	return decoder.Decode(reflect.New(reflect.StructOf(fields)).Interface())
}

func keptAllBut(t *testing.T, what, queued string, payload []byte, keys ...string) {
	t.Helper()
	var before, after map[string]any
	if err := json.Unmarshal([]byte(queued), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payload, &after); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		delete(before, key)
	}
	if !maps.EqualFunc(before, after, func(a, b any) bool { return reflect.DeepEqual(a, b) }) {
		t.Fatalf("%s after the way back = %v, want %v: %v taken off and every other key kept", what, after, before, keys)
	}
}

func TestMigrationTaskHeldHoldsTheTaskOfEachHeldIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, taskHeldVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	issue := func(key, phase string, generation int, heldFrom, reason any) {
		t.Helper()
		if err := exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, held_from, hold_reason)
			values ($1, $1, 'LEGION', 'root', $2, $3, 'in_progress', 'A', 1, $4, $5)`, key, phase, generation, heldFrom, reason); err != nil {
			t.Fatalf("record %s before the migration: %v", key, err)
		}
	}
	task := func(key string, generation int, state, kind string, position int) {
		t.Helper()
		if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, $2, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`, key, generation); err != nil {
			t.Fatalf("record the plan of %s at generation %d before the migration: %v", key, generation, err)
		}
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass)
			values ($1, $2, 'a', 1, 'Build the widget.', $3, $4, $5, 3)`, key, generation, state, kind, position); err != nil {
			t.Fatalf("record task a of %s at generation %d before the migration: %v", key, generation, err)
		}
	}
	issue("LEGION-208", "held", 1, "implementing", "escalated")
	task("LEGION-208", 1, "running", "step", 2)
	issue("LEGION-209", "held", 2, "reviewing", nil)
	task("LEGION-209", 2, "running", "step", 2)
	task("LEGION-209", 1, "running", "step", 2)
	issue("LEGION-210", "held", 1, "implementing", "task-stopped")
	task("LEGION-210", 1, "stopped", "step", 2)
	issue("LEGION-211", "implementing", 1, nil, nil)
	task("LEGION-211", 1, "running", "step", 2)
	issue("LEGION-212", "held", 1, "retro", "children")
	task("LEGION-212", 1, "running", "retro", 0)
	const reason = "the implementer completed implementing, while these Dispatch children of LEGION-213 were open: LEGION-214 (todo)"
	if err := exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at)
		values ('LEGION-213', 'LEGION-213', 'LEGION', 'root', 'awaiting_children', 1, 'in_progress', 'A', 1,
		'reviewing', 'Review the widget.', $1, '2026-11-29 12:00:00+00', '{LEGION-214}', '2026-11-29 12:00:00+00')`, reason); err != nil {
		t.Fatalf("record LEGION-213 waiting on its children before the migration: %v", err)
	}
	task("LEGION-213", 1, "running", "step", 2)
	const issueWait = `select phase || ' ' || children_wait_start || ' ' || children_wait_task || ' ' || children_wait_reason || ' ' ||
		children_wait_since::text || ' ' || children_wait_children::text || ' ' || children_waited_at::text from issues where key = 'LEGION-213'`
	waitBefore := rowsAsText(t, st, issueWait)
	if len(waitBefore) != 1 || !strings.HasPrefix(waitBefore[0], "awaiting_children reviewing Review the widget.") {
		t.Fatalf("LEGION-213's wait before the migration = %v, want awaiting_children holding reviewing", waitBefore)
	}
	const taskWait = `select children_wait_start || '|' || children_wait_task || '|' || children_wait_reason
		from plan_tasks where issue = 'LEGION-213' and task = 'a'`
	if err := exec("update plan_tasks set hold_reason = ''"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update plan_tasks set hold_reason before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	const planTaskWrite = "update pending_task_deliveries set plan_task = ''"
	if err := exec(planTaskWrite); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of pending_task_deliveries.plan_task before the migration = %v, want the column unknown", err)
	}
	claimed := func(role claim.Role) claim.Token {
		t.Helper()
		token, err := claim.NewToken("legion", "LEGION-211", role)
		if err != nil {
			t.Fatal(err)
		}
		if err := exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-211', 'LEGION-211', $2, 1, $3, '/session.jsonl', 'idle', 0, 0, 0, 0)`,
			string(token), string(role), "ses-"+string(role)); err != nil {
			t.Fatalf("record the claim of LEGION-211's %s before the migration: %v", role, err)
		}
		return token
	}
	implementer, tester := claimed(claim.RoleImplementer), claimed(claim.RoleTester)
	const releaseBeforeDelivery = `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, entry, queued_at)
		values ($1, $2, $3, $4, 1, $5, now())`
	if err := exec(releaseBeforeDelivery, string(implementer), "outbox:7", "Build the widget.", "implementing", 2); err != nil {
		t.Fatalf("the release before's write of the pending task of LEGION-211's implementer: %v", err)
	}
	type pending struct {
		id, task, planTask string
		phase              phase.Phase
		generation         uint64
		entry              int64
	}
	pendingOf := func(token claim.Token) pending {
		t.Helper()
		held := onlyClaimOf(t, st, token).Pending
		if held == nil {
			t.Fatalf("the store reads the claim %s with no pending task, want the one the release before wrote", token)
		}
		return pending{id: held.ID, task: held.Task, planTask: held.PlanTask, phase: held.Phase, generation: held.Generation, entry: held.Entry}
	}

	migrateThrough(t, st, stepRunsVersion-1)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if !slices.Contains(claimReadVersions, migration.Version) {
			continue
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s, whose column the store's read of a claim names: %v", migration.Name, err)
		}
	}
	const implementersPlanTask = `select coalesce(plan_task, 'null') from pending_task_deliveries where delivery_id = 'outbox:7'`
	if got := rowsAsText(t, st, implementersPlanTask); !slices.Equal(got, []string{""}) {
		t.Errorf("the plan_task of the pending task the release before wrote, after the migration = %q, want '': a task that names no plan task", got)
	}
	if got, want := pendingOf(implementer), (pending{id: "outbox:7", task: "Build the widget.", phase: phase.Implementing, generation: 1, entry: 2}); got != want {
		t.Errorf("the pending task of LEGION-211's implementer after the migration = %+v, want %+v: the task the release before wrote, with no plan task", got, want)
	}
	if err := exec(planTaskWrite); err != nil {
		t.Fatalf("a write of pending_task_deliveries.plan_task after the migration = %v, want the column to stand", err)
	}
	if err := exec(releaseBeforeDelivery, string(tester), "outbox:8", "Test the widget.", "testing", 3); err != nil {
		t.Fatalf("the release before's write of the pending task of LEGION-211's tester after the migration = %v, want it written: the write names no plan_task", err)
	}
	if got, want := pendingOf(tester), (pending{id: "outbox:8", task: "Test the widget.", phase: phase.Testing, generation: 1, entry: 3}); got != want {
		t.Errorf("the pending task the release before wrote for LEGION-211's tester after the migration = %+v, want %+v: the task it wrote, with no plan task", got, want)
	}
	type stands struct {
		state, reason, kind string
		position, pass      int
	}
	read := func(key string, generation int) stands {
		t.Helper()
		var s stands
		if err := st.Pool().QueryRow(ctx, `select state, hold_reason, running_kind, position, pass
			from plan_tasks where issue = $1 and generation = $2 and task = 'a'`, key, generation).Scan(
			&s.state, &s.reason, &s.kind, &s.position, &s.pass); err != nil {
			t.Fatalf("read task a of %s at generation %d: %v", key, generation, err)
		}
		return s
	}
	wants := []struct {
		key        string
		generation int
		want       stands
	}{
		{"LEGION-208", 1, stands{state: "held", reason: "escalated", kind: "step", position: 2, pass: 3}},
		{"LEGION-209", 2, stands{state: "held", reason: "", kind: "step", position: 2, pass: 3}},
		{"LEGION-209", 1, stands{state: "running", kind: "step", position: 2, pass: 3}},
		{"LEGION-210", 1, stands{state: "stopped", kind: "step", position: 2, pass: 3}},
		{"LEGION-211", 1, stands{state: "running", kind: "step", position: 2, pass: 3}},
		{"LEGION-212", 1, stands{state: "held", reason: "children", kind: "retro", position: 0, pass: 3}},
		{"LEGION-213", 1, stands{state: "running", kind: "step", position: 2, pass: 3}},
	}
	for _, w := range wants {
		if got := read(w.key, w.generation); got != w.want {
			t.Errorf("task a of %s at generation %d after the migration = %+v, want %+v", w.key, w.generation, got, w.want)
		}
	}
	if got := rowsAsText(t, st, taskWait); len(got) != 1 || got[0] != "||" {
		t.Fatalf("the held start of LEGION-213's task after the migration = %v, want none: the issue keeps the wait the release before wrote", got)
	}
	if err := exec(`update plan_tasks set children_wait_start = 'reviewing', children_wait_task = 'Review the widget.', children_wait_reason = $1
		where issue = 'LEGION-213'`, reason); err != nil {
		t.Fatalf("hold the start of LEGION-213's task: %v", err)
	}
	for sql, constraint := range map[string]string{
		`update plan_tasks set hold_reason = 'escalated' where issue = 'LEGION-211'`:    "plan_tasks_hold_reason_held_check",
		`update plan_tasks set hold_reason = 'task-stopped' where issue = 'LEGION-208'`: "plan_tasks_hold_reason_check",
		`update plan_tasks set state = 'paused' where issue = 'LEGION-211'`:             "plan_tasks_state_check",
		`update plan_tasks set children_wait_start = 'merging', children_wait_task = 'Merge it.', children_wait_reason = 'a child is open'
			where issue = 'LEGION-211'`: "plan_tasks_children_wait_start_check",
		`update plan_tasks set children_wait_task = 'Review the widget.' where issue = 'LEGION-211'`: "plan_tasks_children_wait_task_check",
		`update plan_tasks set children_wait_reason = 'a child is open' where issue = 'LEGION-211'`:  "plan_tasks_children_wait_reason_check",
	} {
		if err := exec(sql); !refusedBy(err, "23514", constraint) {
			t.Errorf("%s = %v, want the check %s to refuse it (23514)", sql, err, constraint)
		}
	}

	starts := []struct{ issue, payload string }{
		{"LEGION-211", `{"op":"start","tree":"LEGION-211","role":"implementer","generation":1,"task":"Build the widget.","planTask":"a"}`},
		{"ACME-7", `{"op":"start","tree":"ACME-7","role":"tester","generation":2,"task":"Test the widget.","planTask":"b"}`},
		{"LEGION-208", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"task":"Build the widget."}`},
	}
	startIDs := make([]int64, len(starts))
	for i, s := range starts {
		err := decodeWithout([]byte(s.payload), record.SuperviseRequest{}, taskHeldAddedFields)
		if names := strings.Contains(s.payload, `"planTask"`); names != (err != nil) || names && !strings.Contains(err.Error(), `unknown field "planTask"`) {
			t.Fatalf("the release before decoding %s's start %s = %v, want the strict decode's refusal of planTask alone", s.issue, s.payload, err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('supervise', $1, $2, 0, now(), '', '') returning id`, s.issue, s.payload).Scan(&startIDs[i]); err != nil {
			t.Fatalf("queue %s's start: %v", s.issue, err)
		}
	}

	wayBack := wayBackOf(t, taskHeldVersion, taskHeldRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	for i, s := range starts {
		var payload []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, startIDs[i]).Scan(&payload); err != nil {
			t.Fatalf("read %s's start after the way back: %v", s.issue, err)
		}
		if err := decodeWithout(payload, record.SuperviseRequest{}, taskHeldAddedFields); err != nil {
			t.Errorf("the release before decoding %s's start after the way back = %v, want it decoded: %s", s.issue, err, payload)
		}
		keptAllBut(t, s.issue+"'s start", s.payload, payload, "planTask")
	}
	for _, w := range wants {
		var state string
		if err := st.Pool().QueryRow(ctx, `select state from plan_tasks where issue = $1 and generation = $2 and task = 'a'`,
			w.key, w.generation).Scan(&state); err != nil {
			t.Fatalf("read task a of %s at generation %d after the way back: %v", w.key, w.generation, err)
		}
		want := w.want.state
		if want == "held" {
			want = "running"
		}
		if state != want {
			t.Errorf("task a of %s at generation %d after the way back = %q, want %q, a state the release before reads", w.key, w.generation, state, want)
		}
	}
	if err := exec(`update plan_tasks set state = 'held' where issue = 'LEGION-211'`); !refusedBy(err, "23514", "plan_tasks_state_check") {
		t.Fatalf("a write of a held task after the way back = %v, want the state check of the release before to refuse it (23514)", err)
	}
	if err := exec(`update plan_tasks set hold_reason = ''`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of hold_reason after the way back = %v, want the column gone", err)
	}
	for _, column := range []string{"children_wait_start", "children_wait_task", "children_wait_reason"} {
		if err := exec(`update plan_tasks set ` + column + ` = ''`); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("a write of plan_tasks.%s after the way back = %v, want the column gone", column, err)
		}
	}
	if err := exec(planTaskWrite); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of pending_task_deliveries.plan_task after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, st, issueWait); !slices.Equal(got, waitBefore) {
		t.Fatalf("LEGION-213's wait after the way back = %v, want %v, the issue's one wait as the release before wrote it", got, waitBefore)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261204000100`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	migrateThrough(t, st, stepRunsVersion-1)
	if err := exec(planTaskWrite); err != nil {
		t.Fatalf("a write of pending_task_deliveries.plan_task after the roll forward = %v, want the column to stand again", err)
	}
	for _, w := range wants {
		if got := read(w.key, w.generation); got != w.want {
			t.Errorf("task a of %s at generation %d after the roll forward = %+v, want %+v", w.key, w.generation, got, w.want)
		}
	}
	if got := rowsAsText(t, st, taskWait); len(got) != 1 || got[0] != "||" {
		t.Fatalf("the held start of LEGION-213's task after the roll forward = %v, want none", got)
	}

	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the column again: %v", err)
	}
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}
