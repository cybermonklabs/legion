package store

import (
	"slices"
	"strings"
	"testing"
)

const keptForgottenVersion = 20261229143831

func TestTheKeptForgottenMigrationAndItsWayBackDropTheCompletenessMarksAlone(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, keptForgottenVersion-1)
	marks := func(when string, want ...string) {
		t.Helper()
		rows, err := st.Pool().Query(t.Context(), "select source from processed_events where event_id like 'catch-up%' order by source")
		if err != nil {
			t.Fatalf("read the marks %s: %v", when, err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var source string
			if err := rows.Scan(&source); err != nil {
				t.Fatalf("read a mark %s: %v", when, err)
			}
			got = append(got, source)
		}
		if err := rows.Err(); err != nil || !slices.Equal(got, want) {
			t.Fatalf("the marks %s are %q (%v), want %q", when, got, err, want)
		}
	}
	write := `insert into processed_events (source, event_id) values ('kept-told', 'catch-up'), ('kept-forgotten', 'catch-up LEGION-1 ref'),
		('kept-forgotten-recorded', 'catch-up') on conflict do nothing`
	execAll(t, st, write)
	if applied := migrateThrough(t, st, keptForgottenVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want one", applied)
	}
	marks("after the migration", "kept-forgotten", "kept-told")
	execAll(t, st, write)
	block := wayBackOf(t, keptForgottenVersion, "the release before the daemon records what it forgets")
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'The root in its fifth run', 'done', 5, 'done', 'A', 1, 5)`,
		`insert into processed_events (source, event_id) values
			('kept-forgotten', 'legion-outbox:41 LEGION-1 approval criteria 3/4 run 4 of artifact-criteria'),
			('kept-approval-decided', 'LEGION-1 spec 5'), ('kept-approval-decided', 'LEGION-1 criteria 4'), ('kept-approval-decided', 'LEGION-1 criteria 6'),
			('kept-unread', 'legion-outbox:4'), ('outbox-notice-published', 'legion-outbox:4:7')`,
		`insert into processed_events (source, event_id, processed_at) values ('outbox-notice-published', 'legion-outbox:41:8', now() - interval '30 days')`)
	for _, lost := range []struct{ name, state, undo string }{
		{"whose message ended unread", `insert into processed_events (source, event_id) values ('kept-unread', 'legion-outbox:41')`,
			`delete from processed_events where source = 'kept-unread' and event_id = 'legion-outbox:41'`},
		{"whose message was sent less than 7 days ago", `insert into processed_events (source, event_id) values ('outbox-notice-published', 'legion-outbox:41:9')`,
			`delete from processed_events where event_id = 'legion-outbox:41:9'`},
		{"whose message was sent under a key that names no creation time, 30 days ago", `insert into processed_events (source, event_id, processed_at)
			values ('outbox-notice-published', 'legion-outbox:41', now() - interval '30 days')`, `delete from processed_events where event_id = 'legion-outbox:41' and source = 'outbox-notice-published'`},
		{"of which a copy is queued", `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('notice', 'LEGION-1', '{"kind":"catch-up","resend_of":41}', 0, now(), '')`, `delete from outbox where payload->>'resend_of' = '41'`},
	} {
		execAll(t, st, lost.state)
		if err := KeepPublishedNoticeKey(t.Context(), st.Pool(), "legion-outbox:99:1"); err != nil {
			t.Fatalf("publish another notice, which prunes the keys: %v", err)
		}
		if err := runWayBack(t, st, block); err == nil || !strings.Contains(err.Error(), "criteria of LEGION-1") {
			t.Fatalf("the way back over an approval of an earlier run %s ended with %v, want a refusal that names criteria of LEGION-1", lost.name, err)
		}
		marks("after the refusal over an approval "+lost.name, "kept-forgotten", "kept-forgotten-recorded", "kept-told")
		if applied := migrateThrough(t, st, keptForgottenVersion); applied != 0 {
			t.Fatalf("the migration ran again %d times after a refusal, want none: its version stands", applied)
		}
		execAll(t, st, lost.undo)
	}
	kept := func(when, want string) {
		t.Helper()
		if got := rowsAsText(t, st, `select issue || ' ' || step from readmitted_approvals order by 1`); strings.Join(got, ", ") != want {
			t.Fatalf("the kept approvals %s are %q, want %q", when, got, want)
		}
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-2', 'LEGION-2', 'LEGION', 'A root in its third run', 'planning', 3, 'in_progress', 'B', 1, 0)`,
		`insert into readmitted_approvals (issue, step, approved_version, latest_version) values ('LEGION-1', 'decisions', 1, 2), ('LEGION-2', 'criteria', 3, 4)`,
		`insert into processed_events (source, event_id) values ('kept-approval-owed', 'LEGION-1 spec 5'), ('kept-approval-owed', 'LEGION-1 criteria 4'),
			('kept-approval-owed', 'LEGION-2 criteria 3'), ('kept-approval-owed', 'LEGION-2 spec 2'), ('kept-approval-owed', 'LEGION-2 spec x'), ('kept-approval-owed', 'LEGION-2 another 3')`)
	for _, both := range []struct{ name, state, undo, want string }{
		{"beside the row of the other", `insert into processed_events (source, event_id) values ('kept-approval-owed', 'LEGION-2 spec 3')`,
			`delete from processed_events where event_id = 'LEGION-2 spec 3'`, "criteria and spec of LEGION-2"},
		{"and no row stands", `insert into processed_events (source, event_id) values ('kept-approval-owed', 'LEGION-1 criteria 5')`,
			`delete from processed_events where event_id = 'LEGION-1 criteria 5' and source = 'kept-approval-owed'`, "criteria and spec of LEGION-1"},
	} {
		execAll(t, st, both.state)
		if err := runWayBack(t, st, block); err == nil || !strings.Contains(err.Error(), both.want) {
			t.Fatalf("the way back over a run that owed both approvals %s ended with %v, want a refusal that names %s", both.name, err, both.want)
		}
		marks("after the refusal over a run that owed both approvals "+both.name, "kept-forgotten", "kept-forgotten-recorded", "kept-told")
		kept("after the refusal over a run that owed both approvals "+both.name, "LEGION-1 decisions, LEGION-2 criteria")
		execAll(t, st, both.undo)
	}
	execAll(t, st, `insert into processed_events (source, event_id) values ('kept-unread', 'legion-outbox:41'), ('kept-approval-decided', 'LEGION-1 criteria 5')`)
	if err := runWayBack(t, st, strings.ReplaceAll(block, "<PROJECT>", "LEGION")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	marks("after the way back", "kept-forgotten", "kept-told")
	kept("after the way back", "LEGION-2 criteria")
	if applied := migrateThrough(t, st, keptForgottenVersion); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want one", applied)
	}
	execAll(t, st, `delete from processed_events where source in ('kept-unread', 'kept-approval-decided')`)
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("the way back over an approval whose message was read more than 7 days ago: %v", err)
	}
}
