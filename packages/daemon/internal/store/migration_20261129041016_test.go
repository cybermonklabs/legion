package store

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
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
// admits exactly the kinds the outbox's lanes run (record.OutboxLanes) but queue_timeline_read,
// which admission by signals adds, and project_controller_publish, which the later publication
// migration 20261201022639 admits: no other kind this release queues is refused, and no kind it
// cannot run is admitted. After 20261201022639 the check admits the lanes' kinds but
// queue_timeline_read, and after 20261202091500, which writes the list of 20261201223438 with
// queue_timeline_read added, the lanes' kinds plus the three of verifyingOutboxKinds. Its way
// back, the last paragraph of the migration's header (migrations.WayBack), writes the check again
// with merge_holds_changed, which the release before queues at each change of the document, and
// deletes the migration's version row, so the roll-forward applies the file again and deletes what
// that release queued.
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
	lanesBut := func(left ...record.OutboxKind) []string {
		var lanes []string
		for _, lane := range record.OutboxLanes() {
			for _, kind := range record.LaneKinds(lane) {
				if !slices.Contains(left, kind) {
					lanes = append(lanes, string(kind))
				}
			}
		}
		slices.Sort(lanes)
		return lanes
	}
	requireAdmittedKinds := func(when string, want []string) {
		t.Helper()
		admitted := admittedOutboxKinds(t, store)
		slices.Sort(admitted)
		if !slices.Equal(admitted, want) {
			t.Fatalf("%s the kind check admits %v, want %v", when, admitted, want)
		}
	}
	requireAdmittedKinds("after the merge holds migration",
		lanesBut(record.OutboxKindQueueTimelineRead, record.OutboxKindProjectControllerPublish))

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
	requireAdmittedKinds("after the project controller publication migration", lanesBut(record.OutboxKindQueueTimelineRead))
	migrateThrough(t, store, queueTimelineReadAgainVersion)
	head := lanesBut()
	for _, kind := range verifyingOutboxKinds {
		head = append(head, string(kind))
	}
	slices.Sort(head)
	requireAdmittedKinds("after 20261202091500", head)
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
