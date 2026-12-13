package store

import (
	"strings"
	"testing"
)

func TestAHeldStartsWayBackReturnsItsWordsAndWorksBeforeTheWordsColumn(t *testing.T) {
	t.Parallel()
	const kept = `{"text":"the tester's reason","by":"tester","at":"2026-11-30T18:00:00Z","rest":17,"more":true}`
	for _, withWords := range []bool{false, true} {
		name := "before the words column"
		if withWords {
			name = "with the words column"
		}
		t.Run(name, func(t *testing.T) {
			st := emptyStore(t)
			if withWords {
				if _, err := st.Migrate(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				migrateThrough(t, st, 20261122154643)
			}
			if _, err := st.Pool().Exec(t.Context(), `insert into issues
				(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
				 children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children)
				values ('ACME-1', 'ACME-1', 'ACME', 'a parent', 'awaiting_children', 1, 'in_progress', 'A', 0,
				 'reviewing', 'the held task', 'the held cause', now(), array['ACME-2'])`); err != nil {
				t.Fatal(err)
			}
			if withWords {
				if _, err := st.Pool().Exec(t.Context(), `update issues set children_wait_words = $1::jsonb where key = 'ACME-1'`, kept); err != nil {
					t.Fatal(err)
				}
			}
			_, block, found := strings.Cut(wayBackOf(t, 20261122154643, "the held start"), "\n-- Block D:")
			if !found {
				t.Fatal("the held-start way back has no block D")
			}
			_, block, found = strings.Cut(block, "\n")
			if !found {
				t.Fatal("the held-start way back has no statement after its block D marker")
			}
			var issue, to, start, task, reason string
			var merged bool
			var words []byte
			var children []string
			var mergedChildren *string
			if err := st.Pool().QueryRow(t.Context(), block).Scan(&issue, &to, &merged, &start, &task, &reason,
				&words, &children, &mergedChildren); err != nil {
				t.Fatal(err)
			}
			if issue != "ACME-1" || to != "testing" || merged || start != "reviewing" || task != "the held task" ||
				reason != "the held cause" || len(children) != 1 || children[0] != "ACME-2" || mergedChildren != nil {
				t.Fatalf("returned held start = %q, %q, %t, %q, %q, %q, %v, %v", issue, to, merged, start, task, reason, children, mergedChildren)
			}
			if withWords {
				if !sameJSON(t, words, []byte(kept)) {
					t.Fatalf("returned words = %s, want %s", words, kept)
				}
			} else if words != nil {
				t.Fatalf("returned words before their column = %s, want none", words)
			}
			if got := rowsAsText(t, st, `select phase || ' ' || (children_wait_start is null)::text from issues where key = 'ACME-1'`); len(got) != 1 || got[0] != "testing true" {
				t.Fatalf("parent after the way back = %v, want testing with no held start", got)
			}
		})
	}
}

func TestNotificationWaysBackLeaveOtherProjectsQueuedRows(t *testing.T) {
	t.Parallel()
	type row struct {
		kind, payload string
	}
	for _, tc := range []struct {
		name    string
		version int
		rows    []row
	}{
		{name: "merge queue removal", version: 20261114031356, rows: []row{
			{kind: "merge_queue_read", payload: `{}`}, {kind: "merge_queue_removal", payload: `{}`},
		}},
		{name: "conflict merge forward", version: conflictReadsVersion, rows: []row{
			{kind: "conflict_confirm", payload: `{}`}, {kind: "merge_forward", payload: `{}`},
		}},
		{name: "volume notices", version: volumeNoticesVersion, rows: []row{
			{kind: "notice", payload: `{"kind":"volume-near-full","volume":{"podUid":"pod-a"}}`},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := emptyStore(t)
			migrateThrough(t, st, tc.version)
			for _, issue := range []string{"ACME-1", "OTHER-1"} {
				for _, queued := range append(tc.rows[:len(tc.rows):len(tc.rows)], row{kind: "notice", payload: `{"kind":"worker-died"}`}) {
					if _, err := st.Pool().Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
						values ($1, $2, $3, 0, now(), '')`, queued.kind, issue, queued.payload); err != nil {
						t.Fatal(err)
					}
				}
			}
			block := strings.ReplaceAll(wayBackOf(t, tc.version, tc.name), "<PROJECT>", "ACME")
			for range 2 {
				if _, err := st.Pool().Exec(t.Context(), block); err != nil {
					t.Fatal(err)
				}
			}
			for _, want := range []struct {
				issue string
				rows  int
			}{{issue: "ACME-1", rows: 1}, {issue: "OTHER-1", rows: len(tc.rows) + 1}} {
				var got int
				if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1`, want.issue).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != want.rows {
					t.Errorf("%s queued rows after the way back = %d, want %d", want.issue, got, want.rows)
				}
			}
		})
	}
}
