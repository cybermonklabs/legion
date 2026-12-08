// as_of_cost_test.go holds the derivation of the corpus the record of what a read at a cut costs
// at production's size reads (by the plan's departure D7), from a copy of production's event log
// or from the synthetic log as_of_meaning_cost_test.go writes, and the tests of that derivation.
// The record itself, TestAsOfCostOnACorpusCopy, and the rig it and
// TestAsOfMeaningCostOnASyntheticCorpus time their reads with, are in as_of_cost_corpus_test.go,
// which builds only under the benchdb tag.
package api

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

// asOfCorpusDerived are the tables that testdata/asof_corpus_derive.test.sql writes from the
// copy of the event log, in the order it writes them.
var asOfCorpusDerived = []string{
	"projects", "issues", "artifacts", "artifact_versions", "document_search", "events", "issue_sessions",
	"asks", "comments", "messages",
}

// deriveAsOfCorpus writes, on the first run, the present tables the shadows join on from the copy
// in corpus.events, and the copy into public.events (testdata/asof_corpus_derive.test.sql), then
// vacuums them, as production's tables are (deriveAsOfCorpusWith); a later run finds public.events
// filled and skips the file, and fills issue_sessions where the copy owes that fill
// (fillReusedAsOfCorpus). It reports whether the present tables are derived from corpus.events,
// now or by an earlier run, and answers each with its rows, which it logs (countAsOfCorpus), the
// fill done. A database whose public.events is filled and that holds no corpus.events (a restored
// dump) is not derived: it reports false, answers no counts and logs nothing.
func deriveAsOfCorpus(t *testing.T, database *store.Store) (bool, map[string]int64) {
	t.Helper()
	var filled, copied bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from public.events), to_regclass('corpus.events') is not null`).Scan(&filled, &copied); err != nil {
		t.Fatalf("read whether the copy is derived: %v", err)
	}
	if !copied {
		return false, nil
	}
	if filled {
		fillReusedAsOfCorpus(t, database)
	} else {
		deriveAsOfCorpusWith(t, database, asOfCorpusDerivation(t))
	}
	return true, countAsOfCorpus(t, database)
}

// asOfCorpusDerivation is the text of testdata/asof_corpus_derive.test.sql.
func asOfCorpusDerivation(t *testing.T) string {
	t.Helper()
	statements, err := os.ReadFile("testdata/asof_corpus_derive.test.sql")
	if err != nil {
		t.Fatalf("read the derivation: %v", err)
	}
	return string(statements)
}

// deriveAsOfCorpusWith runs statements, a derivation of the present tables from corpus.events, and
// vacuums the tables it writes: deriveAsOfCorpus's first run, with the file's text.
func deriveAsOfCorpusWith(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, statements); err != nil {
		t.Fatalf("derive the present tables from the copy: %v", err)
	}
	t.Logf("derived the present tables from corpus.events in %v", time.Since(started).Round(time.Millisecond))
	started = time.Now()
	for _, table := range asOfCorpusDerived {
		if _, err := database.Pool.Exec(ctx, "vacuum analyze public."+table); err != nil {
			t.Fatalf("vacuum public.%s: %v", table, err)
		}
	}
	t.Logf("vacuumed the derived tables in %v", time.Since(started).Round(time.Millisecond))
}

// fillReusedAsOfCorpus fills issue_sessions on a copy an earlier run derived, which deriveAsOfCorpus
// does not derive again. A copy that a build before 20261204124950 derived holds its events and no
// (issue, session) pair, and the Migrate that brought it to this head found those events and wrote
// the fill's progress row (20261204124952), so the table answers main's group by over the events
// only once store.FillIssueSessions has run, as a server's boot runs it before any reader of the
// table. On a copy this head derived the fill finds no progress row and writes nothing.
func fillReusedAsOfCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	started := time.Now()
	written, err := database.FillIssueSessions(t.Context())
	if err != nil {
		t.Fatalf("fill issue_sessions on the copy an earlier run derived: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), "vacuum analyze public.issue_sessions"); err != nil {
		t.Fatalf("vacuum public.issue_sessions: %v", err)
	}
	t.Logf("filled issue_sessions on the copy an earlier run derived: %d rows in %v", written, time.Since(started).Round(time.Millisecond))
}

// countAsOfCorpus counts the rows of each table of asOfCorpusDerived, logs them, and answers them by
// table.
func countAsOfCorpus(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64, len(asOfCorpusDerived))
	lines := make([]string, 0, len(asOfCorpusDerived))
	for _, table := range asOfCorpusDerived {
		var rows int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+table).Scan(&rows); err != nil {
			t.Fatalf("count public.%s: %v", table, err)
		}
		counts[table] = rows
		lines = append(lines, fmt.Sprintf("%s %d", table, rows))
	}
	t.Logf("tables derived from the copy of the event log (testdata/asof_corpus_derive.test.sql), with their rows: %s",
		strings.Join(lines, ", "))
	return counts
}

// asOfCorpusFixture writes the small copy of an event log TestAsOfCorpusDerivePopulatesIssueSessions
// derives into corpus.events, which it creates as TestAsOfCostOnACorpusCopy's doc comment says: a
// project's own events, one by a person and one by a session, which name no issue; an issue's
// creation by its architect's session and a later comment of that session; two comments of its
// implementer's session, the earlier one logged after the later, so its first time is not its first
// event's; and a person's comment. main's group by reads two pairs from it, the architect's at its
// creation and the implementer's at its earlier comment.
func asOfCorpusFixture(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create schema corpus;
		create table corpus.events (id bigint primary key, issue_key text, artifact_id uuid, project text,
		    seq integer, type text not null, actor jsonb not null, payload jsonb not null, created_at timestamptz not null);
		insert into corpus.events (id, issue_key, project, seq, type, actor, payload, created_at) values
		  (1, null, 'ACORP', 1, 'project.created', '{"kind":"user","id":"alice"}',
		   '{"key":"ACORP","name":"The corpus"}', '2026-11-02T09:00:00Z'),
		  (2, 'ACORP-1', 'ACORP', 1, 'issue.created', '{"kind":"session","id":"s-architect-ACORP-1"}',
		   '{"key":"ACORP-1","number":1,"title":"The corpus issue","status":"triage"}', '2026-11-02T09:05:00Z'),
		  (3, 'ACORP-1', 'ACORP', 2, 'comment.created', '{"kind":"session","id":"s-implementer-ACORP-1"}',
		   '{"id":"0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c01","body":"The later work"}', '2026-11-02T12:00:00Z'),
		  (4, 'ACORP-1', 'ACORP', 3, 'comment.created', '{"kind":"session","id":"s-implementer-ACORP-1"}',
		   '{"id":"0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c02","body":"The earlier work, logged after"}', '2026-11-02T11:00:00Z'),
		  (5, 'ACORP-1', 'ACORP', 4, 'comment.created', '{"kind":"session","id":"s-architect-ACORP-1"}',
		   '{"id":"0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c03","body":"A later word of the architect"}', '2026-11-02T13:00:00Z'),
		  (6, 'ACORP-1', 'ACORP', 5, 'comment.created', '{"kind":"user","id":"alice"}',
		   '{"id":"0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c04","body":"A person asks"}', '2026-11-02T14:00:00Z'),
		  (7, null, 'ACORP', 2, 'project.updated', '{"kind":"session","id":"s-architect-ACORP-1"}',
		   '{"key":"ACORP","name":"The corpus, renamed"}', '2026-11-02T15:00:00Z')`); err != nil {
		t.Fatalf("write the copy into corpus.events: %v", err)
	}
}

// asOfCorpusPairsInsert is the derivation's statement that writes public.issue_sessions.
var asOfCorpusPairsInsert = regexp.MustCompile(`(?s)\ninsert into public\.issue_sessions .*?;\n`)

// withoutAsOfCorpusPairsInsert is statements, the derivation's text, with its one insert into
// public.issue_sessions removed.
func withoutAsOfCorpusPairsInsert(t *testing.T, statements string) string {
	t.Helper()
	if found := len(asOfCorpusPairsInsert.FindAllStringIndex(statements, -1)); found != 1 {
		t.Fatalf("the derivation holds %d inserts into public.issue_sessions, want 1", found)
	}
	return asOfCorpusPairsInsert.ReplaceAllString(statements, "\n")
}

// mainsAsOfCorpusDerivation is the derivation as a build before 20261204124950 ran it on its own
// schema, which holds no issue_sessions: the file without its insert into the table and without the
// table in its analyze.
func mainsAsOfCorpusDerivation(t *testing.T) string {
	t.Helper()
	statements := withoutAsOfCorpusPairsInsert(t, asOfCorpusDerivation(t))
	const analyzed = "public.issue_sessions, "
	if found := strings.Count(statements, analyzed); found != 1 {
		t.Fatalf("the derivation names %q %d times beside the insert, want once, in its analyze", analyzed, found)
	}
	return strings.Replace(statements, analyzed, "", 1)
}

// firstIssueSessionsMigration is the first of dispatch://INFRA-7766's migrations,
// 20261204124950_issue_sessions.up.sql.
const firstIssueSessionsMigration = 20261204124950

// openBeforeIssueSessions opens a test store this tree's runner migrated through the version that
// sorts immediately before firstIssueSessionsMigration and no further: `main`'s schema, on which a
// test writes what a database held before issue_sessions and then applies the rest with
// database.Migrate.
func openBeforeIssueSessions(t *testing.T) *store.Store {
	t.Helper()
	entries, err := os.ReadDir("../store/migrations")
	if err != nil {
		t.Fatalf("read the migrations directory: %v", err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number < firstIssueSessionsMigration && number > before {
			before = number
		}
	}
	if before == 0 {
		t.Fatalf("no migration sorts before %d", firstIssueSessionsMigration)
	}
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (openBeforeIssueSessions)", before), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
}

// openReusedAsOfCorpus is a copy an earlier build derived, as TestAsOfCostOnACorpusCopy reuses
// one: on `main`'s schema (openBeforeIssueSessions), asOfCorpusFixture in corpus.events and the
// present tables and public.events that build's derivation wrote (mainsAsOfCorpusDerivation), then
// Migrate to this head, whose 20261204124952 found the events and wrote the fill's progress row. It
// fails t unless the fill is owed and issue_sessions holds no pair, the state a fill must end.
func openReusedAsOfCorpus(t *testing.T) *store.Store {
	t.Helper()
	ctx := t.Context()
	database := openBeforeIssueSessions(t)
	asOfCorpusFixture(t, database)
	if _, err := database.Pool.Exec(ctx, mainsAsOfCorpusDerivation(t)); err != nil {
		t.Fatalf("derive the present tables from the copy as main's derivation does: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the copy main's derivation wrote to this head: %v", err)
	}
	var owed, pairs int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from issue_sessions_fill), (select count(*) from issue_sessions)`).Scan(&owed, &pairs); err != nil {
		t.Fatalf("read the fill the migrated copy owes: %v", err)
	}
	if owed != 1 || pairs != 0 {
		t.Fatalf("the copy main's derivation wrote, migrated to this head, holds %d progress rows of the fill and %d pairs, want 1 and 0", owed, pairs)
	}
	return database
}

// asOfCorpusPairs reads a derived copy: how many (issue, session) pairs main's group by answers over
// public.events (legion's sessionWrote), how many rows public.issue_sessions holds that the group by
// does not and how many of the group by's it lacks, first times compared, and how many rows
// issue_sessions_fill holds.
const asOfCorpusPairs = `
	with stored as (select issue_key, session_id, first_at from public.issue_sessions),
	     logged as (select issue_key, actor->>'id' as session_id, min(created_at) as first_at
	                  from public.events
	                 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
	                 group by 1, 2)
	select (select count(*) from logged),
	       (select count(*) from (select * from stored except all select * from logged) extra),
	       (select count(*) from (select * from logged except all select * from stored) missing),
	       (select count(*) from issue_sessions_fill)`

// checkAsOfCorpusPairs fails t where public.issue_sessions differs from main's group by over
// public.events, or holds no pair, where issue_sessions_fill holds a row, or where counts, which
// deriveAsOfCorpus answered, does not hold issue_sessions with the group by's number of pairs. Each
// failure is an Errorf, so a control's run of it can be held to failing it
// (explaintest.RequireControlFails).
func checkAsOfCorpusPairs(t testing.TB, database *store.Store, counts map[string]int64) {
	t.Helper()
	var logged, extra, missing, owed int64
	if err := database.Pool.QueryRow(t.Context(), asOfCorpusPairs).Scan(&logged, &extra, &missing, &owed); err != nil {
		t.Fatalf("read the derived pairs: %v", err)
	}
	if logged == 0 {
		t.Fatalf("public.events holds no session event of an issue, so main's group by names no pair to hold issue_sessions to")
	}
	if extra+missing > 0 {
		t.Errorf("public.issue_sessions differs from main's group by over public.events: it holds %d rows the group by does not, and lacks %d of the group by's %d",
			extra, missing, logged)
	}
	if owed != 0 {
		t.Errorf("issue_sessions_fill holds %d rows after the derivation, want none: the copy still owes its fill", owed)
	}
	if counts["issue_sessions"] != logged {
		t.Errorf("deriveAsOfCorpus counts issue_sessions %d, want main's group by's %d pairs", counts["issue_sessions"], logged)
	}
}

// TestAsOfCorpusDerivePopulatesIssueSessions derives asOfCorpusFixture's copy twice.
//
// (i) A fresh derivation, on a database migrated to this head whose public.events is empty, so
// 20261204124952 wrote no progress row: deriveAsOfCorpus runs testdata/asof_corpus_derive.test.sql
// whole, which turns the events' triggers off while it copies the log into public.events, and so
// writes the (issue, session) pairs itself. public.issue_sessions must equal main's group by over
// public.events, with more than 0 pairs, issue_sessions_fill must hold no row, and the counts
// deriveAsOfCorpus answers must hold issue_sessions with the pairs' number (checkAsOfCorpusPairs).
// Control: the file with its insert into public.issue_sessions removed leaves no pair, and the
// check must fail it.
//
// (ii) A reused corpus (openReusedAsOfCorpus): a copy main's derivation wrote on main's schema,
// migrated to this head, which owes the fill. deriveAsOfCorpus finds public.events filled, skips the
// file, fills issue_sessions and then counts, so the same check holds. Two controls must fail it:
// one that skips the fill, which leaves the progress row and counts 0 pairs, and one that counts
// before it fills, which counts 0 pairs.
func TestAsOfCorpusDerivePopulatesIssueSessions(t *testing.T) {
	t.Parallel()
	t.Run("(i) a fresh derivation", func(t *testing.T) {
		t.Parallel()
		database, control := storetest.Open(t), storetest.Open(t)
		asOfCorpusFixture(t, database)
		asOfCorpusFixture(t, control)

		derived, counts := deriveAsOfCorpus(t, database)
		if !derived {
			t.Fatalf("deriveAsOfCorpus derived no present table from corpus.events")
		}
		checkAsOfCorpusPairs(t, database, counts)

		deriveAsOfCorpusWith(t, control, withoutAsOfCorpusPairsInsert(t, asOfCorpusDerivation(t)))
		controlCounts := countAsOfCorpus(t, control)
		explaintest.RequireControlFails(t, "the derivation without its insert into public.issue_sessions", "the control",
			"a derivation that writes the pairs from one that leaves them to the events' disabled triggers", nil,
			func(tb testing.TB) { checkAsOfCorpusPairs(tb, control, controlCounts) })
	})
	t.Run("(ii) a reused corpus", func(t *testing.T) {
		t.Parallel()
		database, skipped, early := openReusedAsOfCorpus(t), openReusedAsOfCorpus(t), openReusedAsOfCorpus(t)

		derived, counts := deriveAsOfCorpus(t, database)
		if !derived {
			t.Fatalf("deriveAsOfCorpus finds the copy main's derivation wrote not derived")
		}
		checkAsOfCorpusPairs(t, database, counts)

		skippedCounts := countAsOfCorpus(t, skipped)
		explaintest.RequireControlFails(t, "a deriveAsOfCorpus that skips the fill on a reused corpus", "a control",
			"a reused corpus filled before it is counted from one never filled", nil,
			func(tb testing.TB) { checkAsOfCorpusPairs(tb, skipped, skippedCounts) })

		earlyCounts := countAsOfCorpus(t, early)
		fillReusedAsOfCorpus(t, early)
		explaintest.RequireControlFails(t, "a deriveAsOfCorpus that counts a reused corpus before it fills it", "a control",
			"a reused corpus filled before it is counted from one counted before it is filled", nil,
			func(tb testing.TB) { checkAsOfCorpusPairs(tb, early, earlyCounts) })
	})
}
