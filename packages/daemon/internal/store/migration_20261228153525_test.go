package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const issueStopSeqVersion = 20261228153525

const issueStopSeqRelease = "the release that orders a hold against the issue's own todos"

func TestTheIssueStopSeqMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, issueStopSeqVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq, stopped_by)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'done', 2, 'backlog', 'backlog', 'A', 4, 'LEGION-1')`)

	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, issueStopSeqVersion, wayBackOf(t, issueStopSeqVersion, issueStopSeqRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	if got := rowsAsText(t, st, `select key || ' ' || stopped_by || ' ' || stop_seq from issues order by key`); !slices.Equal(got, []string{"LEGION-1 LEGION-1 0"}) {
		t.Fatalf("issues after the migration = %q, want the held row the release before wrote with stop_seq 0", got)
	}
	if _, err := st.Pool().Exec(context.Background(), `update issues set stop_seq = -1 where key = 'LEGION-1'`); err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("a negative stop_seq = %v, want the column's check to refuse it", err)
	}
}

func TestABrokenWayBackOfTheIssueStopSeqMigrationIsSeen(t *testing.T) {
	t.Parallel()
	extra, _ := brokenWayBack(t, issueStopSeqVersion, issueStopSeqRelease, "alter table issues drop column if exists stop_seq;")
	if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column issues.stop_seq ") }) {
		t.Fatalf("the broken way back left %q beside the database before it, want the stop_seq column reported", extra)
	}
}
