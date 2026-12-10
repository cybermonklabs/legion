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
// admits exactly the kinds the outbox's lanes run (record.OutboxLanes) except
// project_controller_publish (admitted by the later 20261201022639), task_branch (admitted by
// the task copies' later 20261202072600), the three added above 20261129041016 (close_read and
// close_wait_publish of 20261201223437, and merge_read of 20261201223438), those a migration
// above 20261203030347 inserts into outbox_kinds (kindsAboveOutboxKinds: cap_prompt of
// 20261204085751, task_pull_requests_close and task_copy_remove of 20261204104442, and wait_due of
// 20261208231848) and the kinds of pullRequestsByRepositoryKinds (rows of outbox_kinds since
// 20261204192929, which no kind check names): no other kind this release queues is refused, and
// no kind it cannot run is admitted. Migrating through 20261201022639 then admits
// project_controller_publish too, and through 20261202072600 (the last migration that writes
// outbox_kind_check) the check admits exactly the kinds of record.OutboxLanes but those of
// kindsAboveOutboxKinds (laneKindsThroughOutboxKinds) and of pullRequestsByRepositoryKinds, and
// still refuses merge_holds_changed. Once Migrate applies every migration above it, including
// 20261203030347 (which replaces the check with outbox_kinds and its foreign key) and
// 20261204192929, outbox_kinds holds exactly record.OutboxLanes and the foreign key still refuses
// merge_holds_changed. Its way back, the last paragraph of the migration's header
// (migrations.WayBack), writes the check again with merge_holds_changed, which the release before
// queues at each change of the document, and deletes the migration's version row, so the
// roll-forward applies the file again and deletes what that release queued.
func TestTheMergeHoldsRowsGoAndTheCheckAdmitsTheLanesKindsAlone(t *testing.T) {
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
	var lanes []string
	for _, kind := range laneKindsThroughOutboxKinds() {
		if kind != record.OutboxKindTaskBranch && !slices.Contains(pullRequestsByRepositoryKinds, kind) {
			lanes = append(lanes, string(kind))
		}
	}
	slices.Sort(lanes)
	addedAbove := []string{"close_read", "close_wait_publish", "merge_read"}
	var atMigration []string
	for _, kind := range lanes {
		if !slices.Contains(addedAbove, kind) {
			atMigration = append(atMigration, kind)
		}
	}
	if len(lanes)-len(atMigration) != len(addedAbove) {
		t.Fatalf("record.OutboxLanes() = %v, want it to include every kind added above 20261129041016 (%v)", lanes, addedAbove)
	}
	requireAdmittedKinds := func(when string, want []string) {
		t.Helper()
		admitted := admittedOutboxKinds(t, store)
		slices.Sort(admitted)
		if !slices.Equal(admitted, want) {
			t.Fatalf("%s the kind check admits %v, want %v", when, admitted, want)
		}
	}
	historicalLanes := slices.DeleteFunc(slices.Clone(atMigration), func(kind string) bool {
		return kind == string(record.OutboxKindProjectControllerPublish)
	})
	requireAdmittedKinds("after the merge holds migration", historicalLanes)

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

	const projectControllerPublishVersion = 20261201022639
	migrateThrough(t, store, projectControllerPublishVersion)
	requireAdmittedKinds("after the project controller publication migration", atMigration)

	migrateThrough(t, store, migrations.TaskCopies)
	every := append(slices.Clone(lanes), string(record.OutboxKindTaskBranch))
	slices.Sort(every)
	requireAdmittedKinds("after the task copies migration", every)
	refused("after the task copies migration")

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through every migration above 20261129041016: %v", err)
	}
	// After every migration outbox_kinds holds each lane kind, those a migration above
	// migrations.OutboxKinds inserts into it (kindsAboveOutboxKinds: 20261204085751's cap_prompt,
	// 20261204104442's task_pull_requests_close and task_copy_remove, and 20261208231848's
	// wait_due; pullRequestsByRepositoryKinds: 20261204192929's two reads) among them.
	held := rowsAsText(t, store, `select kind from outbox_kinds`)
	slices.Sort(held)
	whole := slices.Clone(every)
	for _, kind := range slices.Concat(kindsAboveOutboxKinds, pullRequestsByRepositoryKinds) {
		whole = append(whole, string(kind))
	}
	slices.Sort(whole)
	if !slices.Equal(held, whole) {
		t.Fatalf("after every migration outbox_kinds holds %v, want %v", held, whole)
	}
	if err := queue("merge_holds_changed", `{"project": "LEGION"}`); !refusedForItsKind(err) {
		t.Fatalf("queueing a merge_holds_changed row after every migration = %v, want the foreign key to refuse it (23503)", err)
	}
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
