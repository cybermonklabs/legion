package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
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
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'The root in the fifth run of its tree', 'done', 9, 'done', 'A', 1, 5)`,
		`insert into processed_events (source, event_id) values
			('kept-approval-decided', 'LEGION-1 spec 5'), ('kept-approval-decided', 'LEGION-1 criteria 4'), ('kept-approval-decided', 'LEGION-1 criteria 6'),
			('kept-unread', 'legion-outbox:4'), ('outbox-notice-published', 'legion-outbox:4:7')`,
		`insert into processed_events (source, event_id, processed_at) values ('outbox-notice-published', 'legion-outbox:41:8', now() - interval '30 days')`)
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.MarkKeptForgotten(ctx, tx, record.NewStore(), "LEGION-1", "legion-outbox:41", 4,
			record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepCriteria, Artifact: "artifact-criteria", Approved: 3, Latest: 4}})
	}); err != nil {
		t.Fatalf("record the approval that the earlier run's message told: %v", err)
	}
	for _, lost := range []struct{ name, state, undo string }{
		{"whose message ended unread", `insert into processed_events (source, event_id) values ('kept-unread', 'legion-outbox:41')`,
			`delete from processed_events where source = 'kept-unread' and event_id = 'legion-outbox:41'`},
		{"whose message was sent less than 7 days ago", `insert into processed_events (source, event_id) values ('outbox-notice-published', 'legion-outbox:41:9')`,
			`delete from processed_events where event_id = 'legion-outbox:41:9'`},
		{"whose message was sent under a key that names no creation time, 30 days ago", `insert into processed_events (source, event_id, processed_at)
			values ('outbox-notice-published', 'legion-outbox:41', now() - interval '30 days')`, `delete from processed_events where event_id = 'legion-outbox:41' and source = 'outbox-notice-published'`},
		{"whose message is queued itself", `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
			values (41, 'notice', 'LEGION-1', '{"kind":"catch-up","catch_up":{"generation":4,"launch":1,"kept":{"step":"criteria","approved":3,"latest":4}}}', 0, now(), '')`,
			`delete from outbox where id = 41`},
		{"of which a copy is queued", `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('notice', 'LEGION-1', '{"kind":"catch-up","resend_of":41}', 0, now(), '')`, `delete from outbox where payload->>'resend_of' = '41'`},
	} {
		execAll(t, st, lost.state)
		if err := KeepPublishedNoticeKey(t.Context(), st.Pool(), "legion-outbox:99:1"); err != nil {
			t.Fatalf("publish another notice, which prunes the keys: %v", err)
		}
		if err := runWayBack(t, st, block); err == nil || !strings.Contains(err.Error(), "criteria of LEGION-1") || !strings.Contains(err.Error(), "registered on the root") {
			t.Fatalf("the way back over an approval of an earlier run %s ended with %v, want a refusal that names criteria of LEGION-1 and what ends it", lost.name, err)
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
	owed := func() []string {
		t.Helper()
		return rowsAsText(t, st, `select event_id || ' at ' || processed_at from processed_events where source = 'kept-approval-owed' order by 1`)
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-2', 'LEGION-2', 'LEGION', 'A root in its third run', 'planning', 3, 'in_progress', 'B', 1, 0)`,
		`insert into readmitted_approvals (issue, step, approved_version, latest_version) values ('LEGION-1', 'decisions', 1, 2), ('LEGION-2', 'criteria', 3, 4)`,
		`insert into processed_events (source, event_id) values ('kept-approval-owed', 'LEGION-1 spec 5'), ('kept-approval-owed', 'LEGION-1 criteria 4'),
			('kept-approval-owed', 'LEGION-404 criteria 3'), ('kept-approval-owed', 'LEGION-404 spec 3'), ('kept-approval-owed', 'LEGION-2 spec 2'), ('kept-approval-owed', 'LEGION-2 spec x'), ('kept-approval-owed', 'LEGION-2 another 3')`)
	refuses := func(over, state, undo, names, ends string) {
		t.Helper()
		execAll(t, st, state)
		before := owed()
		if err := runWayBack(t, st, block); err == nil || !strings.Contains(err.Error(), names) || !strings.Contains(err.Error(), ends) {
			t.Fatalf("the way back over %s ended with %v, want a refusal that names %q and %q", over, err, names, ends)
		}
		marks("after the refusal over "+over, "kept-forgotten", "kept-forgotten-recorded", "kept-told")
		kept("after the refusal over "+over, "LEGION-1 decisions, LEGION-2 criteria")
		if after := owed(); !slices.Equal(after, before) {
			t.Fatalf("the records of what a run owed after the refusal over %s are %q, want them as they were, %q", over, after, before)
		}
		if applied := migrateThrough(t, st, keptForgottenVersion); applied != 0 {
			t.Fatalf("the migration ran again %d times after the refusal over %s, want none: its version stands", applied, over)
		}
		execAll(t, st, undo)
	}
	refuses("a run that owed both approvals, and neither stands", `insert into processed_events (source, event_id) values ('kept-approval-owed', 'LEGION-1 criteria 6')`,
		`delete from processed_events where event_id = 'LEGION-1 criteria 6' and source = 'kept-approval-owed'`, "criteria and spec of LEGION-1", "once it is admitted again")
	refuses("a run that owed one approval 30 days ago beside the one that stands", `insert into processed_events (source, event_id, processed_at)
		values ('kept-approval-owed', 'LEGION-2 spec 3', now() - interval '30 days')`,
		`update issues set generation = 4 where key = 'LEGION-2'`, "criteria and spec of LEGION-2", "once it is admitted again")
	catchUp := func(generation, approved, latest int, step, more string) string {
		return fmt.Sprintf(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('notice', 'LEGION-2',
			'{"kind":"catch-up",%s"catch_up":{"generation":%d,"launch":1,"kept":{%s"approved":%d,"latest":%d}}}', 0, now(), '')`, more, generation, step, approved, latest)
	}
	execAll(t, st, catchUp(4, 3, 4, `"step":"criteria",`, ""), catchUp(3, 3, 5, `"step":"criteria",`, ""), catchUp(3, 2, 4, `"step":"criteria",`, ""),
		strings.Replace(catchUp(3, 3, 4, `"step":"criteria",`, ""), `"generation":3`, `"generation":"x"`, 1),
		`insert into processed_events (source, event_id) values ('kept-approval-decided', 'LEGION-2 criteria 4'), ('kept-approval-owed', 'LEGION-2 criteria 4'), ('kept-approval-owed', 'LEGION-2 another 4')`,
		`update issues set phase = 'done', status = 'done' where key = 'LEGION-2'`)
	for name, queued := range map[string]string{
		"a queued message of an earlier run":         catchUp(3, 3, 4, `"step":"criteria",`, ""),
		"a queued message of one that names no step": catchUp(3, 3, 4, "", ""),
		"a queued copy of one that names another":    catchUp(3, 3, 4, `"step":"spec",`, `"resend_of":7,`),
	} {
		refuses(name, queued, `delete from outbox where payload #> '{catch_up,kept}' @> '{"approved":3,"latest":4}' and payload #>> '{catch_up,generation}' = '3'`,
			"criteria of LEGION-2", "until the daemon has finished the message. Where no admission has decided on the step since, the way back can refuse once more")
	}
	execAll(t, st, `insert into processed_events (source, event_id) values ('kept-unread', 'legion-outbox:41'), ('kept-approval-decided', 'LEGION-1 criteria 5')`)
	before := owed()
	if err := runWayBack(t, st, strings.ReplaceAll(block, "<PROJECT>", "LEGION")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	marks("after the way back", "kept-forgotten", "kept-told")
	kept("after the way back", "LEGION-2 criteria")
	if after := owed(); len(before) != 10 || !slices.Equal(after, before) {
		t.Fatalf("the records of what a run owed after the way back are %q, want the 10 from before it, %q", after, before)
	}
	if applied := migrateThrough(t, st, keptForgottenVersion); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want one", applied)
	}
	execAll(t, st, `delete from processed_events where source in ('kept-unread', 'kept-approval-decided')`,
		`insert into processed_events (source, event_id, processed_at) values ('outbox-notice-published', 'legion-outbox:41:8', now() - interval '30 days')`)
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("the way back over an approval whose message was read more than 7 days ago: %v", err)
	}
}
