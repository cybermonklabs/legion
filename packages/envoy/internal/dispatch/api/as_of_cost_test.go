package api

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// asOfCorpusDerived are the tables that testdata/asof_corpus_derive.test.sql writes from the
// copy of the event log, in the order it writes them.
var asOfCorpusDerived = []string{
	"projects", "issues", "artifacts", "artifact_versions", "artifact_version_counts", "document_search", "events",
	"issue_sessions", "asks", "comments", "messages",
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
