package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const treeStallNoticesToArchitectsVersion = 20261231093908

// TestTheTreeStallNoticeMovesToTheArchitectAndItsWayBackReturnsIt runs the migration that sends the notice of a
// stopped tree to its root's architect: it deletes each queued controller notice of the kind and clears its root's
// marker, so the next pass tells the architect. Its way back deletes the queued architect notices an earlier daemon
// cannot decode and clears their roots' markers, so the earlier daemon tells its controller. Nothing else changes.
func TestTheTreeStallNoticeMovesToTheArchitectAndItsWayBackReturnsIt(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, treeStallNoticesToArchitectsVersion-1)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, moved_at, tree_stalled_told_at)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'pending', 'admitted', 1, 'todo', 'A', 1, now() - interval '8 hours', now() - interval '8 hours'),
		        ('LEGION-209', 'LEGION-209', 'LEGION', 'delivered', 'admitted', 1, 'todo', 'B', 2, now() - interval '9 hours', now() - interval '9 hours')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		 values ('controller_notice', 'LEGION-208', '{"kind":"tree-stalled","reason":"LEGION-208 has stopped"}', 0, now(), ''),
		        ('controller_notice', 'LEGION-208', '{"kind":"tick","held":[]}', 0, now(), ''),
		        ('notice', 'LEGION-209', '{"kind":"worker-died","role":"implementer"}', 0, now(), '')`)
	const outbox = `select issue || ': ' || kind || ': ' || (payload->>'kind') from outbox order by id`
	marker := func(root string) string {
		t.Helper()
		got := rowsAsText(t, store, `select coalesce(tree_stalled_told_at::text, 'null') from issues where key = $1`, root)
		if len(got) != 1 {
			t.Fatalf("read the marker of %s: %v", root, got)
		}
		return got[0]
	}
	delivered := marker("LEGION-209")

	if applied := migrateThrough(t, store, treeStallNoticesToArchitectsVersion); applied != 1 {
		t.Fatalf("the migration applied %d versions, want itself alone", applied)
	}
	if got, want := rowsAsText(t, store, outbox), []string{"LEGION-208: controller_notice: tick", "LEGION-209: notice: worker-died"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the migration = %v, want %v: the queued controller tree-stalled notice deleted, nothing else", got, want)
	}
	if got := marker("LEGION-208"); got != "null" {
		t.Fatalf("the marker of the root whose controller notice was deleted is %s, want null, so the next pass tells its architect", got)
	}
	if got := marker("LEGION-209"); got != delivered {
		t.Fatalf("the marker of the root with no queued notice is %s, want %s", got, delivered)
	}

	execAll(t, store,
		`update issues set tree_stalled_told_at = moved_at where key = 'LEGION-208'`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		 values ('notice', 'LEGION-208', '{"kind":"tree-stalled","role":"architect","reason":"LEGION-208 has stopped"}', 0, now(), '')`)
	block, err := migrations.WayBack(treeStallNoticesToArchitectsVersion)
	if err != nil {
		t.Fatalf("read the migration's way back: %v", err)
	}
	if err := runWayBack(t, store, block); err != nil {
		t.Fatalf("run the migration's way back: %v", err)
	}
	if got, want := rowsAsText(t, store, outbox), []string{"LEGION-208: controller_notice: tick", "LEGION-209: notice: worker-died"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after the way back = %v, want %v: the queued architect tree-stalled notice deleted, nothing else", got, want)
	}
	if got := marker("LEGION-208"); got != "null" {
		t.Fatalf("after the way back the marker of the root whose architect notice was deleted is %s, want null, so the earlier daemon tells its controller", got)
	}
	if got := marker("LEGION-209"); got != delivered {
		t.Fatalf("after the way back the marker of the root with no queued notice is %s, want %s", got, delivered)
	}
	if applied := migrateThrough(t, store, treeStallNoticesToArchitectsVersion); applied != 1 {
		t.Fatalf("the roll forward after the way back applied %d versions, want the migration alone", applied)
	}
}
