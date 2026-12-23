package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// backlinkWokenWithin bounds how long after a write's commit, by the database's clock, the
// server stores the count of the issue the write cites: the wait for its mark to ripen (refs'
// backlinkMarkDelay, 250 ms) and the pass that counts it, with room for a loaded machine.
const backlinkWokenWithin = 800 * time.Millisecond

// TestTheServerCountsAWriteOnItsMarksWake holds configureWakes' wake of the issue backlink count's
// mark loop: a server whose fill has ended and whose marks are all counted stores the count of an
// issue a committed comment cites within backlinkWokenWithin of the commit.
//
// Control: configureWakes without `backlinkMarksWake = listenerHub.Wake(refs.BacklinkMarksChannel)`
// leaves the write's raw mark in the inbox. The loop's probe reads only the issue marks a pass has
// taken, so the count is never stored and the wait for it gives up.
func TestTheServerCountsAWriteOnItsMarksWake(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('WAK', 'Wakes', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 select 'WAK-' || g, 'WAK', g, 'An issue the backlink count counts ' || g, '{"kind":"user","id":"alice"}', 'A'
		 from generate_series(1, 2) g`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the issues: %v\n%s", err, statement)
		}
	}
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	testwait.Until(t, "the count's fill to end and every mark to be counted", func() (string, bool) {
		var ended, counted bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from issue_backlink_count_definitions where fill_ended_at is not null),
			  not exists (select 1 from issue_backlink_marks)
			  and not exists (select 1 from issue_backlink_mark_queue)
			  and not exists (select 1 from issue_backlink_issue_marks)
		`).Scan(&ended, &counted); err != nil {
			t.Fatalf("read the fill's end and the marks: %v", err)
		}
		return fmt.Sprintf("fill ended %t, every mark counted %t\n%s", ended, counted, process.Output.String()), ended && counted
	})

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var comment string
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('WAK-2', '{"kind":"user","id":"alice"}', 'cites WAK-1')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'WAK-1', 'mentions')`, comment); err != nil {
		t.Fatalf("cite WAK-1: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	var committed time.Time
	if err := database.Pool.QueryRow(ctx, `select pg_catalog.clock_timestamp()`).Scan(&committed); err != nil {
		t.Fatalf("read the database's clock after the commit: %v", err)
	}

	var stored time.Time
	testwait.Until(t, "the server to store WAK-1's count of the comment that cites it", func() (string, bool) {
		if err := database.Pool.QueryRow(ctx, `
			select counted_at from issue_backlink_counts where issue_key = 'WAK-1' and part = ''
		`).Scan(&stored); err != nil {
			t.Fatalf("read WAK-1's stored count: %v", err)
		}
		return fmt.Sprintf("WAK-1's count stored at %s, the write committed by %s\n%s", stored, committed, process.Output.String()), stored.After(committed)
	})
	if took := stored.Sub(committed); took >= backlinkWokenWithin {
		t.Errorf("the server stored WAK-1's count %s after the write's commit, not within %s\n%s",
			took, backlinkWokenWithin, process.Output.String())
	}
}
