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

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func deriveAsOfCorpus(t *testing.T, database *store.Store) (bool, map[string]int64) {
	t.Helper()
	derived, counts, err := prepareAsOfCorpus(t.Context(), t.Output(), database)
	if err != nil {
		t.Fatal(err)
	}
	return derived, counts
}

func deriveAsOfCorpusWith(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	if err := applyAsOfCorpusDerivation(t.Context(), t.Output(), database, statements); err != nil {
		t.Fatal(err)
	}
}

func fillReusedAsOfCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	if err := refillAsOfCorpusIssueSessions(t.Context(), t.Output(), database); err != nil {
		t.Fatal(err)
	}
}

func fillAsOfSearchItems(t *testing.T, database *store.Store) asOfSearchItemsPrepared {
	t.Helper()
	prepared, err := prepareAsOfSearchItems(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

func countAsOfCorpus(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	counts, err := measureAsOfCorpusCounts(t.Context(), t.Output(), database)
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

// asOfCorpusFixture writes the small copy of an event log TestAsOfCorpusDerivePopulatesIssueSessions
// derives into corpus.events, which it creates as MeasureAsOfCost's doc comment says: a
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
	statements := withoutAsOfCorpusPairsInsert(t, asOfCorpusSQL)
	const analyzed = "public.issue_sessions, "
	if found := strings.Count(statements, analyzed); found != 1 {
		t.Fatalf("the derivation names %q %d times beside the insert, want once, in its analyze", analyzed, found)
	}
	return strings.Replace(statements, analyzed, "", 1)
}

// firstIssueSessionsMigration is the first migration of the issue_sessions table and its fill,
// 20261204124950_issue_sessions.up.sql.
const firstIssueSessionsMigration = 20261204124950

// openReusedAsOfCorpus clones one migrated copy from before the fill ran. The live check and
// both controls start with the same derived rows and an outstanding fill but mutate separate
// databases.
func openReusedAsOfCorpus(t *testing.T) *store.Store {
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
	database := storetest.OpenBuilt(t, storetest.Built{
		Key:  "as-of corpus derived before issue_sessions and migrated with the fill owed",
		From: storetest.Template1,
		Build: func(ctx context.Context, databaseURL string) error {
			database, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			defer database.Pool.Close()
			if err := database.MigrateThrough(ctx, before); err != nil {
				return fmt.Errorf("migrate to before issue_sessions: %w", err)
			}
			asOfCorpusFixture(t, database)
			if _, err := database.Pool.Exec(ctx, mainsAsOfCorpusDerivation(t)); err != nil {
				return fmt.Errorf("derive the present tables from the copy as main's derivation does: %w", err)
			}
			if err := database.Migrate(ctx); err != nil {
				return fmt.Errorf("migrate the copy main's derivation wrote to this head: %w", err)
			}
			return nil
		},
	})
	var owed, pairs int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from issue_sessions_fill), (select count(*) from issue_sessions)`).Scan(&owed, &pairs); err != nil {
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

		deriveAsOfCorpusWith(t, control, withoutAsOfCorpusPairsInsert(t, asOfCorpusSQL))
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

// asOfCorpusSearchItems is what search_items holds of asOfCorpusFixture's issue and its comments:
// each row's kind, id and name, in that order, a row to a line.
const asOfCorpusSearchItems = `select coalesce(string_agg(kind || ' ' || id || ' ' || name, E'\n' order by kind, id), '')
	from public.search_items where issue_key = 'ACORP-1' and kind in ('issue', 'comment')`

// checkAsOfSearchItems fails t unless search_items holds asOfCorpusFixture's issue, named by its key
// and the title its creation gives it, and its four comments, and the fill is recorded done. Each
// failure is an Errorf, so a control's run of it can be held to failing it
// (explaintest.RequireControlFails).
func checkAsOfSearchItems(t testing.TB, database *store.Store) {
	t.Helper()
	var held string
	var done bool
	if err := database.Pool.QueryRow(t.Context(), asOfCorpusSearchItems).Scan(&held); err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select done from public.search_items_fill`).Scan(&done); err != nil {
		t.Fatalf("read the search items fill: %v", err)
	}
	want := strings.Join([]string{
		"comment 0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c01 ",
		"comment 0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c02 ",
		"comment 0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c03 ",
		"comment 0b5c1a52-7a4e-4c1e-9f0e-1c1d2a3b4c04 ",
		"issue ACORP-1 " + store.SearchNameOfIssue("ACORP-1", "The corpus issue"),
	}, "\n")
	if held != want {
		t.Errorf("search_items holds of the derived issue and its comments:\n%s\nwant:\n%s", held, want)
	}
	if !done {
		t.Errorf("the search items fill is not recorded done, so a search of the present refuses the corpus")
	}
}

// TestAsOfCorpusFillsSearchItemsAfterTheDerivation derives asOfCorpusFixture's copy on a database
// migrated to this head and fills search_items after it (fillAsOfSearchItems): the table must hold
// the issue and its four comments, the rows a search of the present reads, with the fill recorded
// done (checkAsOfSearchItems). A second call on the filled corpus runs no fill and builds no index:
// the fill's completed_at is unchanged. Control: the same derivation without the fill, which the
// check must fail.
func TestAsOfCorpusFillsSearchItemsAfterTheDerivation(t *testing.T) {
	t.Parallel()
	database, control := storetest.Open(t), storetest.Open(t)
	for _, corpus := range []*store.Store{database, control} {
		asOfCorpusFixture(t, corpus)
		if derived, _ := deriveAsOfCorpus(t, corpus); !derived {
			t.Fatalf("deriveAsOfCorpus derived no present table from corpus.events")
		}
	}
	fillAsOfSearchItems(t, database)
	checkAsOfSearchItems(t, database)
	completed := func() time.Time {
		t.Helper()
		var at time.Time
		if err := database.Pool.QueryRow(t.Context(), `select completed_at from public.search_items_fill`).Scan(&at); err != nil {
			t.Fatalf("read when the search items fill finished: %v", err)
		}
		return at
	}
	first := completed()
	if again := fillAsOfSearchItems(t, database); again.filled || len(again.built) != 0 {
		t.Errorf("a second fillAsOfSearchItems on the filled corpus filled: %t and built %q; want no fill and no index built", again.filled, again.built)
	}
	if now := completed(); !now.Equal(first) {
		t.Errorf("after a second fillAsOfSearchItems the fill finished at %s; want %s, unchanged, since the filled corpus needs no fill", now, first)
	}
	explaintest.RequireControlFails(t, "the derivation without fillAsOfSearchItems", "the control",
		"a corpus whose search_items is filled after the derivation from one left as the derivation leaves it", nil,
		func(tb testing.TB) { checkAsOfSearchItems(tb, control) })
}
