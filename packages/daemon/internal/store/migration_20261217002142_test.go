package store

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// 20261217002142 drops the key head:<task> from the joined inputs of each task that is not done.
// A release before this one added an ancestry read's answer to the inputs a task's pass carried, so
// a row can hold head:<task> at its joined head beside an input that read did not find, and this
// release counts coverage at that head only where head:<task> stands. Without the marker the daemon
// reads the head once more and keeps that read's answer alone. A done task's row, every other key
// and the marker of another task stay.
//
// Its way back drops the key read:<task>, the digest of a read's compared inputs this release
// writes, which the release before would take for an input head, and deletes its version row, so a
// roll forward drops again the markers the release before wrote in between; the markers it dropped
// are not written back. Each run of it forgets the read facts this release applied (outbox events
// keyed task-head-read:), so the same read asked again after a roll forward is applied, not dropped
// as a duplicate; every other processed event stays.
//
// The faults it catches are a migration that leaves head:<task> on a task that is not done, one
// that drops another key, a done task's marker or the marker of another task, a way back that
// leaves read:<task> or drops another key, a way back that keeps its version row, under which a
// roll forward leaves the markers the release before wrote, and a roll forward that keeps a read
// fact, or forgets another event.
func TestTheTaskHeadsReadAgainMigrationDropsEachUnfinishedTasksMarker(t *testing.T) {
	t.Parallel()
	const version = 20261217002142
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	task := func(id, state, inputs string) {
		t.Helper()
		exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, passed_head, joined_head, joined_inputs)
			values ('LEGION-2', 1, $1, 1, 'Build it.', $2, 'head-' || $1, 'head-' || $1, $3::jsonb)`, id, state, inputs)
	}
	inputsOf := func(id string) map[string]string {
		t.Helper()
		var raw []byte
		if err := st.Pool().QueryRow(ctx, `select joined_inputs from plan_tasks where issue = 'LEGION-2' and task = $1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		inputs := map[string]string{}
		if err := json.Unmarshal(raw, &inputs); err != nil {
			t.Fatal(err)
		}
		return inputs
	}
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-2', 1, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now())`)
	task("c", "passed", `{"a": "head-a", "head:c": "head-c"}`)
	task("d", "done", `{"a": "head-a", "head:d": "head-d"}`)
	task("e", "waiting", `{"c": "head-c", "head:c": "head-c", "head:e": "head-e"}`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]map[string]string{
		"c": {"a": "head-a"},
		"d": {"a": "head-a", "head:d": "head-d"},
		"e": {"c": "head-c", "head:c": "head-c"},
	} {
		if got := inputsOf(id); !maps.Equal(got, want) {
			t.Errorf("the joined inputs of task %s after the migration = %v, want %v", id, got, want)
		}
	}

	// This release's reads write read:<task> beside their answers, on tasks done and not.
	exec(`update plan_tasks set joined_inputs = joined_inputs || jsonb_build_object('read:' || task, 'digest-' || task) where issue = 'LEGION-2'`)
	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	exec(wayBack)
	for id, want := range map[string]map[string]string{
		"c": {"a": "head-a"},
		"d": {"a": "head-a", "head:d": "head-d"},
		"e": {"c": "head-c", "head:c": "head-c"},
	} {
		if got := inputsOf(id); !maps.Equal(got, want) {
			t.Errorf("the joined inputs of task %s after the way back = %v, want %v", id, got, want)
		}
	}
	exec(`update plan_tasks set joined_inputs = joined_inputs || jsonb_build_object('head:' || task, joined_head) where issue = 'LEGION-2'`)
	events := map[[2]string]bool{
		{"outbox", "task-head-read:LEGION-2:1:c:1:1:1:1:head-c:digest:"}:   false,
		{"outbox", "task-attestations:LEGION-2:1:c:1:1:1:1:head-c:digest"}: true,
		{"github", "task-head-read:delivery"}:                              true,
	}
	for event := range events {
		exec(`insert into processed_events (source, event_id) values ($1, $2)`, event[0], event[1])
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]map[string]string{
		"c": {"a": "head-a"},
		"d": {"a": "head-a", "head:d": "head-d"},
		"e": {"c": "head-c", "head:c": "head-c"},
	} {
		if got := inputsOf(id); !maps.Equal(got, want) {
			t.Errorf("the joined inputs of task %s after the way back and a roll forward = %v, want %v", id, got, want)
		}
	}
	for event, kept := range events {
		var marked bool
		if err := st.Pool().QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`, event[0], event[1]).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		if marked != kept {
			t.Errorf("the processed event %s %s after the roll forward is kept %t, want %t", event[0], event[1], marked, kept)
		}
	}
}
