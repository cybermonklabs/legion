package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const issueVersionsVersion = 20261230133601

const issueVersionsRelease = "the release that records an issue row's version and the revision its priorities come from"

func TestTheIssueVersionsMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, issueVersionsVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq, priority)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'in_progress', 'A', 4, 1)`)

	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, issueVersionsVersion, wayBackOf(t, issueVersionsVersion, issueVersionsRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	if got := rowsAsText(t, st, `select key || ' ' || priority || ' ' || priority_seq || ' ' || row_version from issues order by key`); !slices.Equal(got, []string{"LEGION-1 1 0 1"}) {
		t.Fatalf("issues after the migration = %q, want the row the release before wrote with its priority, priority_seq 0 and row_version 1", got)
	}
	for _, set := range []string{"priority_seq = -1", "row_version = 0"} {
		if _, err := st.Pool().Exec(context.Background(), `update issues set `+set+` where key = 'LEGION-1'`); err == nil || !strings.Contains(err.Error(), "check") {
			t.Errorf("%s = %v, want the column's check to refuse it", set, err)
		}
	}
}

func TestABrokenWayBackOfTheIssueVersionsMigrationIsSeen(t *testing.T) {
	t.Parallel()
	extra, _ := brokenWayBack(t, issueVersionsVersion, issueVersionsRelease, "drop column if exists row_version, ")
	if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column issues.row_version ") }) {
		t.Fatalf("the broken way back left %q beside the database before it, want the row_version column reported", extra)
	}
}
