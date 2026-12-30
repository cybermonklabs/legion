package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const issuePrioritySeqVersion = 20261230080512

const issuePrioritySeqRelease = "the release that records the revision an issue's priorities come from"

func TestTheIssuePrioritySeqMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, issuePrioritySeqVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq, priority)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'in_progress', 'A', 4, 1)`)

	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, issuePrioritySeqVersion, wayBackOf(t, issuePrioritySeqVersion, issuePrioritySeqRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	if got := rowsAsText(t, st, `select key || ' ' || priority || ' ' || priority_seq from issues order by key`); !slices.Equal(got, []string{"LEGION-1 1 0"}) {
		t.Fatalf("issues after the migration = %q, want the row the release before wrote with its priority and priority_seq 0", got)
	}
	if _, err := st.Pool().Exec(context.Background(), `update issues set priority_seq = -1 where key = 'LEGION-1'`); err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("a negative priority_seq = %v, want the column's check to refuse it", err)
	}
}

func TestABrokenWayBackOfTheIssuePrioritySeqMigrationIsSeen(t *testing.T) {
	t.Parallel()
	extra, _ := brokenWayBack(t, issuePrioritySeqVersion, issuePrioritySeqRelease, "alter table issues drop column if exists priority_seq;")
	if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column issues.priority_seq ") }) {
		t.Fatalf("the broken way back left %q beside the database before it, want the priority_seq column reported", extra)
	}
}
