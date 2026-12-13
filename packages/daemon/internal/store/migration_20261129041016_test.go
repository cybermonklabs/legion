package store

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// dropMergeHoldsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const dropMergeHoldsVersion = 20261129041016

// dropMergeHoldsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const dropMergeHoldsRelease = "the release that removes the project merge holds"

// 20261129041016 removes what the project merge holds left in the store: each queued
// merge_holds_changed row, the merger's message that the project's merge holds
// document changed, and each queued notice of the kind merge-holds-changed, the architect's. This
// release decodes neither (record.DecodeOutboxPayload knows no such kind, and validNoticeKind no
// such notice), so a row left queued would fail at every attempt. The migration also writes
// outbox_kind_check again without merge_holds_changed. The negative control is the store before
// the migration, which holds both rows and admits the kind. Every other row stays: a notice of
// another kind and a merge-queue removal, the merger's other held message. After it the check
// refuses merge_holds_changed. Its way back, the last paragraph of the migration's header
// (migrations.WayBack), writes the check again with merge_holds_changed, which the release before
// queues at each change of the document, and deletes the migration's version row, so the
// roll-forward applies the file again and deletes what that release queued.
func TestTheMergeHoldsRowsGoAndTheCheckRefusesTheirKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, dropMergeHoldsVersion-1)
	queue := func(kind, payload string) error {
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2::jsonb, 0, now(), '')`, kind, payload)
		return err
	}
	queueTheReleaseBeforesRows := func(when string) {
		t.Helper()
		for _, row := range []struct{ kind, payload string }{
			{"merge_holds_changed", `{"project": "LEGION"}`},
			{"notice", `{"kind": "merge-holds-changed", "role": "architect", "phase": "accepting", "reason": "The merge holds of project LEGION changed."}`},
		} {
			if err := queue(row.kind, row.payload); err != nil {
				t.Fatalf("queue a %s row %s, as the release before does: %v", row.kind, when, err)
			}
		}
	}
	queueTheReleaseBeforesRows("before the migration")
	for _, row := range []struct{ kind, payload string }{
		{"notice", `{"kind": "child-closed", "role": "architect", "reason": "LEGION-209 is done"}`},
		{"merge_queue_removal", `{"number": 42, "head": "c0de"}`},
	} {
		if err := queue(row.kind, row.payload); err != nil {
			t.Fatalf("queue a %s row: %v", row.kind, err)
		}
	}
	const queued = `select kind || ' ' || coalesce(payload->>'kind', '-') from outbox order by id`
	all := []string{"merge_holds_changed -", "notice merge-holds-changed", "notice child-closed", "merge_queue_removal -"}
	if got := rowsAsText(t, store, queued); !slices.Equal(got, all) {
		t.Fatalf("the queued rows before the migration = %q, want %q", got, all)
	}
	kept := []string{"notice child-closed", "merge_queue_removal -"}
	refused := func(when string) {
		t.Helper()
		err := queue("merge_holds_changed", `{"project": "LEGION"}`)
		if err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
			t.Fatalf("queueing a merge_holds_changed row %s = %v, want the kind constraint to refuse it", when, err)
		}
	}

	migrateThrough(t, store, dropMergeHoldsVersion)
	if got := rowsAsText(t, store, queued); !slices.Equal(got, kept) {
		t.Fatalf("the queued rows after the migration = %q, want %q: the merge holds' two rows gone, every other row kept", got, kept)
	}
	refused("after the migration")
	expected := []string{
		"dispatch_status", "dispatch_message", "notice", "controller_notice", "supervise", "gate_seed",
		"linger_close", "workspace_remove", "issue_branch", "issue_suspend", "check_wake",
		"check_look", "check_bound", "role_message", "phase_ended", "issue_bundle", "issue_release",
		"gated_steps_publish", "claim_release", "hook_prompt", "design_gates_publish", "update_ask",
		"merge_queue_read", "merge_queue_removal", "role_holders_publish", "step_record", "plan_record",
		"conflict_confirm", "merge_forward", "design_changes", "pending_basis_seed", "reparent_seed",
		"state_change", "state_admission", "state_boot", "retro_bound",
	}
	requireAdmittedKinds := func(when string) {
		t.Helper()
		admitted := admittedOutboxKinds(t, store)
		slices.Sort(admitted)
		want := slices.Sorted(slices.Values(expected))
		if !slices.Equal(admitted, want) {
			t.Fatalf("%s the kind check admits %v, want %v", when, admitted, want)
		}
	}
	requireAdmittedKinds("after the merge holds migration")

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, dropMergeHoldsVersion, dropMergeHoldsRelease)); err != nil {
		t.Fatalf("run the way back of %s: %v", dropMergeHoldsRelease, err)
	}
	const version = `select count(*)::text from schema_version where version = 20261129041016`
	if got := rowsAsText(t, store, version); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("after the way back the version row = %v, want none", got)
	}
	queueTheReleaseBeforesRows("after the way back")

	migrateThrough(t, store, dropMergeHoldsVersion)
	if got := rowsAsText(t, store, queued); !slices.Equal(got, kept) {
		t.Fatalf("the queued rows after the roll-forward = %q, want %q: the rows the release before queued gone again", got, kept)
	}
	refused("after the roll-forward")
	requireAdmittedKinds("after the roll-forward")

	const projectControllerPublishVersion = 20261201022639
	migrateThrough(t, store, projectControllerPublishVersion)
	expected = append(expected, "project_controller_publish")
	requireAdmittedKinds("after the project controller publication migration")

	migrateThrough(t, store, migrations.TaskCopies)
	expected = append(expected, "close_read", "close_wait_publish", "merge_read", "task_branch")
	requireAdmittedKinds("after the task copies migration")
	refused("after the task copies migration")

	migrateThrough(t, store, migrations.OutboxKinds)
	requireTableKinds := func(when string) {
		t.Helper()
		held := rowsAsText(t, store, `select kind from outbox_kinds order by kind`)
		want := slices.Sorted(slices.Values(expected))
		if !slices.Equal(held, want) {
			t.Fatalf("%s outbox_kinds holds %v, want %v", when, held, want)
		}
	}
	requireTableKinds("after the outbox kinds migration")
	if err := queue("merge_holds_changed", `{"project": "LEGION"}`); !refusedForItsKind(err) {
		t.Fatalf("queueing a merge_holds_changed row with the kind table = %v, want the foreign key to refuse it (23503)", err)
	}
	migrateThrough(t, store, dropOutboxKindsVersion-1)
	expected = append(expected, "cap_prompt", "pull_request_link_read", "pull_request_branch_read")
	requireTableKinds("before the kind table is dropped")

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through every migration above 20261129041016: %v", err)
	}
	if tableExists(t, store, "outbox_kinds") {
		t.Fatal("the completed upgrade kept the dropped outbox_kinds table")
	}
	var kinds []string
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			kinds = append(kinds, string(kind))
		}
	}
	queueOnIssues(t, store, 500, kinds)
}

// admittedOutboxKinds is each kind the outbox's kind check names, in the order
// pg_get_constraintdef renders the check.
func admittedOutboxKinds(t *testing.T, store *Store) []string {
	t.Helper()
	var check string
	if err := store.Pool().QueryRow(context.Background(), `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'outbox'::regclass and conname = 'outbox_kind_check'`).Scan(&check); err != nil {
		t.Fatalf("read the outbox's kind check: %v", err)
	}
	var kinds []string
	for _, match := range regexp.MustCompile(`'([a-z_]+)'::`).FindAllStringSubmatch(check, -1) {
		kinds = append(kinds, match[1])
	}
	if len(kinds) == 0 {
		t.Fatalf("the outbox's kind check names no kind: %s", check)
	}
	return kinds
}
