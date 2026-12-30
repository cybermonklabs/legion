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
