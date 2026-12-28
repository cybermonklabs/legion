package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const mergedNewWorkVersion = 20261201223438

const mergedNewWorkRelease = "the release that adds the request kind, the merge read kind and the never-merged column"

const (
	mergedNewWorkRequest = `insert into defects (issue, generation, kind, text, role, reported_at)
		values ('ACME-1', 2, 'request', 'Reopened after an early close: the export drops its header', 'person', now())`
	mergedNewWorkRead = `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('merge_read', 'ACME-1', '{"issue": "ACME-1", "generation": 2, "requester": "person", "request": "todo"}', 0, now(), '')`
	mergedNewWorkConfirmed = `select never_merged_confirmed::text from issues where key = 'ACME-1'`
)

func TestTheMigrationOfMergedNewWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := emptyStore(t)
	migrateThrough(t, store, mergedNewWorkVersion-1)
	execAll(t, store, doneByChecksIssue("ACME-1", "ACME-1", "done", "done", 2, 2))
	for name, statement := range map[string]string{"a request": mergedNewWorkRequest, "a merge read": mergedNewWorkRead, "the confirmation": mergedNewWorkConfirmed} {
		if _, err := store.Pool().Exec(ctx, statement); err == nil {
			t.Fatalf("%s before the migration was taken, want it refused: %s", name, statement)
		}
	}
	const kept = `select row(key, tree, phase, generation, status)::text from issues order by key`
	before := rowsAsText(t, store, kept)

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the merged-new-work migration: %v", err)
	}

	for name, statement := range map[string]string{"a request": mergedNewWorkRequest, "a merge read": mergedNewWorkRead} {
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s after the migration = %v, want it taken", name, err)
		}
	}
	if got := rowsAsText(t, store, mergedNewWorkConfirmed); !reflect.DeepEqual(got, []string{"false"}) {
		t.Fatalf("the confirmation of the issue the upgrade found = %v, want false", got)
	}
	if got := rowsAsText(t, store, kept); !reflect.DeepEqual(got, before) {
		t.Fatalf("the issues after the migration = %v, want them as they were: %v", got, before)
	}

	block := wayBackOf(t, mergedNewWorkVersion, mergedNewWorkRelease)
	notice := func(kind, noticeKind string) string {
		return `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('` + kind + `', 'ACME-1', '{"kind": "` + noticeKind + `"}', 0, now(), '')`
	}

	released := emptyStore(t)
	migrateThroughKeepingTheAnswerRecords(t, released, mergedNewWorkVersion-1)
	releasedShape := schemaShape(t, released)
	for _, tc := range []struct {
		name   string
		seed   []string
		lists  [3]string
		outbox []string
	}{
		{name: "an open request", seed: []string{
			mergedNewWorkRequest,
			`insert into defects (issue, generation, kind, text, role, reported_at, withdrawn_at, withdraw_reason)
				values ('ACME-1', 2, 'request', 'a withdrawn request', 'controller', now(), now(), 'the work is done')`,
		}, lists: [3]string{`"text":"Reopened after an early close: the export drops its header"`, "[]", "[]"}},
		{name: "a pending merge read", seed: []string{
			mergedNewWorkRead, notice("notice", "merge-unread"), notice("controller_notice", "merge-unread"), notice("notice", "worker-died"),
		}, lists: [3]string{"[]", `"issue":"ACME-1"`, "[]"}, outbox: []string{"notice worker-died"}},
		{name: "an unconsumed confirmation", seed: []string{
			doneByChecksIssue("ACME-2", "ACME-2", "done", "backlog", 2, 2),
			`update issues set never_merged_confirmed = true where key = 'ACME-2'`,
		}, lists: [3]string{"[]", "[]", `["ACME-2"]`}},
	} {
		t.Run("its way back of "+tc.name, func(t *testing.T) {
			store := emptyStore(t)
			migrateThrough(t, store, migrations.OutboxKinds)
			execAll(t, store, doneByChecksIssue("ACME-1", "ACME-1", "done", "todo", 2, 2))
			execAll(t, store, tc.seed...)
			conn := openWayBackConn(t, store)
			runTheWaysBack(t, conn, mergedNewWorkVersion, migrations.OutboxKinds, "ACME")
			notices, err := conn.run(t, block, "")
			if err != nil {
				t.Fatalf("run the way back: %v", err)
			}
			if len(notices) != 3 {
				t.Fatalf("the way back printed %q, want its three lists", notices)
			}
			for i, want := range tc.lists {
				if want == "[]" && !strings.HasSuffix(notices[i], ": []") || want != "[]" && !strings.Contains(notices[i], want) {
					t.Fatalf("list %d of the way back = %q, want it to hold %s", i+1, notices[i], want)
				}
			}
			if strings.Contains(notices[0], "a withdrawn request") {
				t.Fatalf("the list of open requests = %q, which names a withdrawn one", notices[0])
			}
			if got := rowsAsText(t, store, `select kind || ' ' || coalesce(payload->>'kind', '') from outbox order by id`); !slices.Equal(got, tc.outbox) {
				t.Fatalf("the outbox after the way back = %v, want %v: the merge reads and the merge-unread notices go, and every other row stays", got, tc.outbox)
			}
			if got := schemaShape(t, store); !reflect.DeepEqual(got, releasedShape) {
				extra, missing := shapeDiff(got, releasedShape)
				t.Fatalf("the store after the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
			}
		})
	}
}

func TestTheWayBackOfMergedNewWorkRunsAfterTheDoneByChecksBlocks(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, treeRunVersion)
	seedTheWait(t, store, "ACME")
	blockA, blockB := doneByChecksWayBack(t)
	conn := openWayBackConn(t, store)
	runTheWaysBackFromTheTreeRunThroughTheTaskCopies(t, conn)
	if _, err := conn.run(t, blockA, "ACME"); err != nil {
		t.Fatalf("run block A of the done-by-checks way back for ACME: %v", err)
	}
	if _, err := conn.run(t, blockB, ""); err != nil {
		t.Fatalf("run block B of the done-by-checks way back: %v", err)
	}

	if _, err := conn.run(t, wayBackOf(t, mergedNewWorkVersion, mergedNewWorkRelease), ""); err != nil {
		t.Fatalf("run this release's way back after the done-by-checks blocks: %v", err)
	}

	released := emptyStore(t)
	migrateThroughKeepingTheAnswerRecords(t, released, doneByChecksVersion-1)
	if got, want := schemaShape(t, store), schemaShape(t, released); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the store after the way back is not the store the release before done-by-checks migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got := timesRecorded(t, store, doneByChecksVersion); got != 0 {
		t.Fatalf("the done-by-checks version rows after the way back = %d, want none", got)
	}
	if got := timesRecorded(t, store, mergedNewWorkVersion); got != 0 {
		t.Fatalf("this migration's version rows after the way back = %d, want none, so the roll forward applies it again", got)
	}
}
