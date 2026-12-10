package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// publishedControllerNoticesVersion is the version of the migration this file tests, so a test can
// name the store of the release before it whatever lands beside it.
const publishedControllerNoticesVersion = 20261202161332

// publishedControllerNoticesRelease names the release whose way back the migration's header
// carries, as a failure to read that block names it.
const publishedControllerNoticesRelease = "the release that keeps each notice published to the controller"

// runThePublishedControllerNoticesWayBack runs the way back of the release that keeps each notice
// published to the controller on conn, which a rollback past it runs after the way back of the same
// release's 20261205230000_launch_profile (runTheLaunchProfileWayBack) and before the ways back of
// every earlier release, 20261206031656_next_change_follows_repo's, then
// 20261204192929_pull_requests_by_repository_and_number's, then the sign-off wake's, then the
// three of runTheClaimTokenWaysBack, since a rollback runs the newest release's ways back first,
// whatever their stamps.
func runThePublishedControllerNoticesWayBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	if _, err := conn.run(t, wayBackOf(t, publishedControllerNoticesVersion, publishedControllerNoticesRelease), ""); err != nil {
		t.Fatalf("run the way back of %s: %v", publishedControllerNoticesRelease, err)
	}
}

// The way back of the release that keeps each notice published to the controller, run as the
// migration's header and its rollback file, docs/rollbacks/20261202161332_published_controller_notices.md,
// carry it: one transaction, here on a connection of its own. The store is migrated through this
// migration and no migration above it by stamp. A rollback runs the way back of one of those, the
// same release's 20261205230000_launch_profile, before this one, and the ways back of the others
// after it, since their releases reached main earlier. The store holds a published notice beside
// an issue the release before reads. The way back drops the table, with the notice in it, keeps
// the issue and leaves the store exactly the store the release before migrated, every migration
// below this one. The header says each statement runs again with no error, so the block runs a
// second time and must leave the store as the first run left it. The roll forward then applies
// this migration again, and no migration above it by stamp: the table comes back, empty, and the
// schema is the one this release migrated.
//
// The negative control is the block without its drop, after which the store holds the table, which
// the store of the release before lacks.
func TestTheWayBackOfPublishedControllerNotices(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, publishedControllerNoticesVersion)
	execAll(t, store,
		doneByChecksIssue("ACME-1", "ACME-1", "implementing", "in_progress", 1, 1),
		`insert into published_controller_notices (id, project, issue, payload, published_at)
			values (7, 'ACME', 'ACME-1', '{"origin": "daemon", "class": "notice", "key": "outbox:7"}', now())`,
	)
	const issues = `select row(key, tree, phase, generation, status)::text from issues order by key`
	issuesBefore := rowsAsText(t, store, issues)
	migrated := schemaShape(t, store)
	released := emptyStore(t)
	migrateThrough(t, released, publishedControllerNoticesVersion-1)
	releasedShape := schemaShape(t, released)

	block := wayBackOf(t, publishedControllerNoticesVersion, publishedControllerNoticesRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", publishedControllerNoticesRelease, block)
	}
	conn := openWayBackConn(t, store)
	for run := 1; run <= 2; run++ {
		runThePublishedControllerNoticesWayBack(t, conn)
		if got := rowsAsText(t, store, issues); !reflect.DeepEqual(got, issuesBefore) {
			t.Fatalf("the issues after run %d of the way back = %v, want them as they were: %v", run, got, issuesBefore)
		}
		if got := schemaShape(t, store); !reflect.DeepEqual(got, releasedShape) {
			extra, missing := shapeDiff(got, releasedShape)
			t.Fatalf("the store after run %d of the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", run, extra, missing)
		}
	}

	migrateThrough(t, store, publishedControllerNoticesVersion)
	if got := schemaShape(t, store); !reflect.DeepEqual(got, migrated) {
		extra, missing := shapeDiff(got, migrated)
		t.Fatalf("the store after the roll forward is not the store this release migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got := rowsAsText(t, store, `select count(*)::text from published_controller_notices`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("published_controller_notices after the roll forward holds %v rows, want none: the way back dropped the notice", got)
	}
}
