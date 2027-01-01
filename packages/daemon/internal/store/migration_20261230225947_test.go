package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const issueLinksSeqVersion = 20261230225947

const issueLinksSeqRelease = "the release that records the sequence of an issue's links"

func TestTheIssueLinksSeqMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, issueLinksSeqVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'done', 2, 'todo', 'todo', 'A', 4)`,
		`insert into pull_request_links (issue, repo, number) values ('LEGION-1', 'acme/widgets', 8)`)
	links := func(what string) {
		t.Helper()
		if got := rowsAsText(t, st, `select issue || ' ' || repo || '#' || number from pull_request_links order by issue, repo, number`); !slices.Equal(got, []string{"LEGION-1 acme/widgets#8"}) {
			t.Fatalf("pull_request_links %s = %q, want the link the release before wrote", what, got)
		}
	}

	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, issueLinksSeqVersion, wayBackOf(t, issueLinksSeqVersion, issueLinksSeqRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	if got := rowsAsText(t, st, `select key || ' ' || links_seq || ' ' || last_dispatch_seq from issues order by key`); !slices.Equal(got, []string{"LEGION-1 0 4"}) {
		t.Fatalf("issues after the migration = %q, want the row the release before wrote with links_seq 0 and its sequence 4", got)
	}
	links("after the migration, its way back and the migration again")
	if _, err := st.Pool().Exec(context.Background(), `update issues set links_seq = -1 where key = 'LEGION-1'`); err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("a negative links_seq = %v, want the column's check to refuse it", err)
	}
}

func TestABrokenWayBackOfTheIssueLinksSeqMigrationIsSeen(t *testing.T) {
	t.Parallel()
	extra, _ := brokenWayBack(t, issueLinksSeqVersion, issueLinksSeqRelease, "alter table issues drop column if exists links_seq;")
	if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column issues.links_seq ") }) {
		t.Fatalf("the broken way back left %q beside the database before it, want the links_seq column reported", extra)
	}
}

func TestThePullRequestLinkVersionsMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	const version = 20270101001601
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'first', 'done', 2, 'todo', 'todo', 'A', 4),
		       ('LEGION-2', 'LEGION-2', 'LEGION', 'second', 'done', 2, 'todo', 'todo', 'B', 5)`,
		`insert into pull_request_links (issue, repo, number) values ('LEGION-1', 'Acme/Widgets', 8)`)

	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, version, wayBackOf(t, version, "the release that records pull request link ownership versions"))
	if len(backExtra)+len(backMissing)+len(againExtra)+len(againMissing) != 0 {
		t.Fatalf("migration round trip added or lost objects: way back +%q -%q, forward again +%q -%q", backExtra, backMissing, againExtra, againMissing)
	}
	if got := rowsAsText(t, st, `select issue || ' ' || repo || '#' || number from pull_request_links`); !slices.Equal(got, []string{"LEGION-1 Acme/Widgets#8"}) {
		t.Fatalf("the original links are %q after the round trip", got)
	}

	checkVersions := func(when string, want ...string) {
		t.Helper()
		got := rowsAsText(t, st, `select repo || '#' || number || ' ' || version from pull_request_link_versions order by repo, number`)
		if !slices.Equal(got, want) {
			t.Fatalf("link versions %s = %q, want %q", when, got, want)
		}
	}
	checkVersions("after backfill", "acme/widgets#8 1")
	execAll(t, st, `insert into pull_request_links (issue, repo, number) values ('LEGION-2', 'Acme/Widgets', 9)`,
		`update pull_request_links set issue = 'LEGION-2' where number = 8`,
		`update pull_request_links set refused = 'other-issue' where number = 8`)
	checkVersions("after an insert, an ownership transfer and a metadata write", "acme/widgets#8 2", "acme/widgets#9 1")
	execAll(t, st, `update pull_request_links set repo = 'Acme/Renamed' where number = 8`,
		`delete from pull_request_links where number = 9`)
	checkVersions("after a repository rename and an unlink", "acme/renamed#8 1", "acme/widgets#8 3", "acme/widgets#9 2")
	execAll(t, st, `delete from issues where key = 'LEGION-2'`)
	checkVersions("after a cascaded removal", "acme/renamed#8 2", "acme/widgets#8 3", "acme/widgets#9 2")
}
