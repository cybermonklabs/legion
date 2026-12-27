package main

import (
	"strings"
	"testing"
	"time"
)

const splitView = "change the table and the view in two migration files, so that no transaction holds both"

// TestViewProbeDeadlockControls runs a migration that changes a table and then the view over it. A
// new session of the view holds the view while it waits for the table, so each needs what the other
// has.
func TestViewProbeDeadlockControls(t *testing.T) {
	c := newHeldControls(t)
	const viewed = "alter table source add column note text;\ncreate or replace view dependent as select id, note from source;\n"

	for _, row := range []struct {
		name, sql, killed string
		after             time.Duration
	}{
		{"postgresql_kills_the_reader", viewed, "the new reader", 0},
		{"postgresql_kills_the_migration", "set local lock_timeout = '2500ms';\n" + viewed, "the migration", 1500 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			migration := c.named(t, "20261207110000_viewed.up.sql", row.sql)
			got, view := c.judgeUnder(judgingContext(t), t, migration, "public.dependent", row.after)
			if len(got.Facts.Missing) != 0 {
				t.Errorf("a deadlock with a new session is a failure, and the runs lack %q", got.Facts.Missing)
			}
			if status := statusOf(t, got, ruleReaderWait); status != statusFail {
				t.Errorf("reader-wait = %s, want %s", status, statusFail)
			}
			if lines := linesWith(reportText(got), "rule="+ruleReaderWait, "deadlock with the migration (40P01)",
				"view public.dependent", "table public.source", "PostgreSQL killed "+row.killed, splitView); len(lines) != 1 {
				t.Errorf("%d reader-wait failures name the deadlock, both relations, the side killed and the remedy, want 1", len(lines))
			}
			if status := statusOf(t, got, ruleOneTable); status != statusPass {
				t.Errorf("one-table = %s, want %s: a view is no second table", status, statusPass)
			}
			if len(view.Readers) != 2 || len(view.Writers) != 2 || len(view.Holds) != 1 {
				t.Errorf("the runs kept %+v, want a reader and a writer of each phase and the hold", view)
			}
		})
	}

	t.Run("the_500ms_line_ends_the_cycle_first", func(t *testing.T) {
		got := c.judge(judgingContext(t), t, underBounds+viewed)
		text := reportText(got)
		t.Logf("measured vector: %s\nreport:\n%s", got.summary(), text)
		if len(got.Facts.Missing) != 0 {
			t.Errorf("a cycle that the lock bound ended was measured whole, and the runs lack %q", got.Facts.Missing)
		}
		for _, rule := range []string{ruleReaderWait, ruleWriterBound, ruleHold} {
			if status := statusOf(t, got, rule); status == statusIncomplete {
				t.Errorf("%s = %s, want a verdict on what was measured", rule, status)
			}
		}
		if strings.Contains(text, "40P01") {
			t.Error("the report names a deadlock, and the lock bound ends the cycle before PostgreSQL looks for one")
		}
		if lines := linesWith(text, "table=public.dependent ", "cycle=reader", "view public.dependent", "table public.source", splitView); len(lines) != 1 {
			t.Errorf("%d lines name the cycle with the reader, both relations and the remedy, want 1", len(lines))
		}
	})
}
