package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestMigrationDropsTheAdmissionTimersNoticesAndTheTicksLists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, admissionTimerNoticesDroppedVersion-1)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 1, 'todo', 'A', 1)`)
	for _, row := range []struct{ kind, payload string }{
		{"notice", `{"kind":"design-gate-overdue","role":"architect","treeGeneration":1,"reason":"overdue"}`},
		{"controller_notice", `{"kind":"tree-stalled","reason":"LEGION-208 has stopped"}`},
		{"controller_notice", `{"kind":"tick","silent":[{"issue":"LEGION-208","role":"implementer","lastStep":"2026-12-24T00:00:00Z","silent":"30m0s"}],"stalledMerges":[{"issue":"LEGION-208","task":"default","repo":"acme/widgets","number":7}]}`},
		{"controller_notice", `{"kind":"tick","held":[]}`},
		{"notice", `{"kind":"worker-died","role":"implementer"}`},
		{"dispatch_message", `{"kind":"tree-stalled","body":"unrelated row"}`},
		{"check_bound", `{"openedAt":"2026-12-24T00:00:00Z"}`},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2, 0, now(), '')`, row.kind, row.payload); err != nil {
			t.Fatalf("seed a %s row: %v", row.kind, err)
		}
	}
	outbox := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select kind || ':' || coalesce(payload->>'kind', '') || ':' || (payload ? 'silent')::text || ':' ||
			(payload ? 'stalledMerges')::text from outbox order by id`)
	}
	want := []string{
		"controller_notice:tick:false:false",
		"controller_notice:tick:false:false",
		"notice:worker-died:false:false",
		"dispatch_message:tree-stalled:false:false",
		"check_bound::false:false",
	}

	if applied := migrateThrough(t, store, admissionTimerNoticesDroppedVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations, want it alone", applied)
	}
	if got := outbox(); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the migration = %v, want %v: every queued design-gate-overdue and tree-stalled notice deleted, "+
			"each queued tick without its silent and stalledMerges lists, nothing else touched", got, want)
	}

	block, err := migrations.WayBack(admissionTimerNoticesDroppedVersion)
	if err != nil {
		t.Fatalf("read the way back of %d: %v", admissionTimerNoticesDroppedVersion, err)
	}
	if err := runWayBack(t, store, block); err != nil {
		t.Fatalf("run the way back of %d: %v", admissionTimerNoticesDroppedVersion, err)
	}
	if got := outbox(); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the way back = %v, want %v: the rows the migration deleted do not come back", got, want)
	}
	if applied := migrateThrough(t, store, admissionTimerNoticesDroppedVersion); applied != 1 {
		t.Fatalf("the roll forward after the way back applied %d migrations, want the migration alone", applied)
	}
	if got := outbox(); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the roll forward = %v, want %v", got, want)
	}
}

// TestDirectUpgradeHandsThePendingQuietTreeNoticeToItsArchitect upgrades a store from before the retirement of
// the admission timers in one run: the retirement keeps the pending controller notice of a quiet tree, and the
// release that tells the root's architect instead deletes it and clears its root's marker, so the next pass
// tells the architect. The marker of a tree whose notice was delivered stays.
func TestDirectUpgradeHandsThePendingQuietTreeNoticeToItsArchitect(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	before := migrateThrough(t, store, admissionTimerNoticesDroppedVersion-1)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, store, `select pg_typeof(version)::text from schema_version limit 1`); !reflect.DeepEqual(got, []string{"bigint"}) {
		t.Fatalf("schema versions before retirement have type %v, want bigint", got)
	}
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, moved_at, tree_stalled_told_at)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'resumed', 'admitted', 1, 'todo', 'A', 1, now(), now() - interval '8 hours'),
		        ('LEGION-209', 'LEGION-209', 'LEGION', 'delivered', 'admitted', 1, 'todo', 'B', 2, now() - interval '9 hours', now() - interval '9 hours')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error, first_publish)
		 values ('controller_notice', 'LEGION-208', '{"kind":"tree-stalled","reason":"LEGION-208 was quiet before its latest move"}',
		         1, now(), 'controller unavailable',
		         '{"message":"tree-stalled on LEGION-208","payload":"{\"kind\":\"tree-stalled\",\"reason\":\"LEGION-208 was quiet before its latest move\"}","dedupe_key":"original-notice"}')`)

	versions := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select version::text from schema_version where version in ($1, $2) order by version`,
			admissionTimerNoticesDroppedVersion, quietTreeNoticeRecoveryVersion)
	}
	notice := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select to_jsonb(outbox)::text from outbox
			where project = 'LEGION' and issue = 'LEGION-208' and kind = 'controller_notice' and payload->>'kind' = 'tree-stalled' order by id`)
	}
	marker := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select tree_stalled_told_at::text from issues
			where project = 'LEGION' and key = 'LEGION-208' and key = tree and tree_stalled_told_at < moved_at`)
	}
	if got := versions(); len(got) != 0 {
		t.Fatalf("retirement and recovery were already recorded before the upgrade: %v", got)
	}
	originalNotice := notice()
	if len(originalNotice) != 1 {
		t.Fatalf("before the upgrade, found %v, want one pending tree-stalled controller notice", originalNotice)
	}
	originalMarker := marker()
	if len(originalMarker) != 1 {
		t.Fatalf("before the upgrade, found %v, want a quiet-tree marker older than the root's current movement", originalMarker)
	}
	deliveredMarker := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select tree_stalled_told_at::text from issues
			where project = 'LEGION' and key = 'LEGION-209' and key = tree and tree_stalled_told_at = moved_at`)
	}
	originalDelivered := deliveredMarker()
	if len(originalDelivered) != 1 {
		t.Fatalf("before the upgrade, found %v, want one marker for the quiet tree that already received its notice", originalDelivered)
	}

	applied, err := store.Migrate(t.Context())
	if err != nil {
		t.Fatalf("run the direct upgrade: %v", err)
	}
	if got, wantApplied := versions(), len(all)-before; applied != wantApplied || len(got) != 2 {
		t.Fatalf("the direct upgrade recorded %d new versions and recorded %v for retirement and recovery, want %d new versions including both", applied, got, wantApplied)
	}
	if got := rowsAsText(t, store, `select count(distinct xmin::text)::text from schema_version where version in ($1, $2)`,
		admissionTimerNoticesDroppedVersion, quietTreeNoticeRecoveryVersion); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("the preserving upgrade recorded retirement and recovery in %v transactions, want one", got)
	}
	if got := notice(); len(got) != 0 {
		t.Errorf("pending quiet-tree controller notice after the direct upgrade = %v, want none: the root's architect is told instead", got)
	}
	if got := rowsAsText(t, store, `select coalesce(tree_stalled_told_at::text, 'null') from issues
		where project = 'LEGION' and key = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"null"}) {
		t.Errorf("quiet-tree marker of the pending notice's root after the direct upgrade = %v, want null, so the next pass tells its architect", got)
	}
	if got := deliveredMarker(); !reflect.DeepEqual(got, originalDelivered) {
		t.Errorf("delivered tree's marker after the direct upgrade = %v, want %v", got, originalDelivered)
	}
}

func TestQuietTreeNoticeWayBackClearsOnlyThePendingNoticesMarker(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, admissionTimerNoticesDroppedVersion-1)
	if _, err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("upgrade the store before rollback: %v", err)
	}
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, moved_at, tree_stalled_told_at)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'pending', 'admitted', 1, 'todo', 'A', 1, now() - interval '8 hours', now() - interval '8 hours'),
		        ('LEGION-209', 'LEGION-209', 'LEGION', 'delivered', 'admitted', 1, 'todo', 'B', 2, now() - interval '9 hours', now() - interval '9 hours')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		 values ('controller_notice', 'LEGION-208', '{"kind":"tree-stalled","reason":"LEGION-208 has stopped"}', 0, now(), ''),
		        ('controller_notice', 'LEGION-208', '{"kind":"tick","held":[]}', 0, now(), '')`)

	const outbox = `select id::text || ': ' || issue || ': ' || kind || ': ' || payload::text from outbox`
	pending := rowsAsText(t, store, outbox+` where issue = 'LEGION-208' and kind = 'controller_notice' and payload->>'kind' = 'tree-stalled'`)
	unrelated := rowsAsText(t, store, outbox+` where issue = 'LEGION-208' and kind = 'controller_notice' and payload->>'kind' = 'tick'`)
	if all := rowsAsText(t, store, outbox+` order by id`); len(pending) != 1 || len(unrelated) != 1 || len(all) != 2 {
		t.Fatalf("before the way back, found %v, want exactly one pending quiet-tree notice and one unrelated controller notice", all)
	}
	marker := func(root string) []string {
		t.Helper()
		return rowsAsText(t, store, `select coalesce(tree_stalled_told_at::text, 'null') from issues
			where project = 'LEGION' and key = $1 and key = tree`, root)
	}
	pendingMarker, deliveredMarker := marker("LEGION-208"), marker("LEGION-209")
	if len(pendingMarker) != 1 || pendingMarker[0] == "null" || len(deliveredMarker) != 1 || deliveredMarker[0] == "null" {
		t.Fatalf("before the way back, pending marker = %v and delivered marker = %v, want both set", pendingMarker, deliveredMarker)
	}

	block, err := migrations.WayBack(quietTreeNoticeRecoveryVersion)
	if err != nil {
		t.Fatalf("read the quiet-tree recovery migration's way back: %v", err)
	}
	if err := runWayBack(t, store, block); err != nil {
		t.Fatalf("run the quiet-tree recovery migration's way back: %v", err)
	}
	checkAfterRollback := func(stage string) {
		t.Helper()
		if got := rowsAsText(t, store, outbox+` order by id`); !reflect.DeepEqual(got, unrelated) {
			t.Errorf("outbox %s = %v, want only the original unrelated notice %v", stage, got, unrelated)
		}
		if got := marker("LEGION-208"); !reflect.DeepEqual(got, []string{"null"}) {
			t.Errorf("marker for the pending notice %s = %v, want null", stage, got)
		}
		if got := marker("LEGION-209"); !reflect.DeepEqual(got, deliveredMarker) {
			t.Errorf("marker for the delivered notice %s = %v, want %v", stage, got, deliveredMarker)
		}
	}
	checkAfterRollback("after the way back")
	if applied, err := store.Migrate(t.Context()); err != nil || applied != 0 {
		t.Fatalf("roll forward applied %d migrations, want none: %v", applied, err)
	}
	checkAfterRollback("after roll forward")
}
