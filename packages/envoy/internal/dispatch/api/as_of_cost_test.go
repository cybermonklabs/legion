package api

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var asOfCorpusDerived = []string{
	"projects", "issues", "artifacts", "artifact_versions", "artifact_version_counts", "document_search", "events",
	"issue_sessions", "asks", "comments", "messages",
}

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

func asOfCorpusDerivation(t *testing.T) string {
	t.Helper()
	statements, err := os.ReadFile("testdata/asof_corpus_derive.test.sql")
	if err != nil {
		t.Fatalf("read the derivation: %v", err)
	}
	return string(statements)
}

// deriveAsOfCorpusWith runs statements, a derivation of the present tables from corpus.events, fills
// the typed histories (fillAsOfCorpusHistories), and vacuums the tables it writes:
// deriveAsOfCorpus's first run, with the file's text.
func deriveAsOfCorpusWith(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, statements); err != nil {
		t.Fatalf("derive the present tables from the copy: %v", err)
	}
	t.Logf("derived the present tables from corpus.events in %v", time.Since(started).Round(time.Millisecond))
	fillAsOfCorpusHistories(t, database, true)
	started = time.Now()
	for _, table := range asOfCorpusDerived {
		if _, err := database.Pool.Exec(ctx, "vacuum analyze public."+table); err != nil {
			t.Fatalf("vacuum public.%s: %v", table, err)
		}
	}
	t.Logf("vacuumed the derived tables in %v", time.Since(started).Round(time.Millisecond))
}

// fillAsOfCorpusHistories runs each typed history's fill as a server runs it (store.FillHistory),
// in the order of store.HistoryEntities, until its progress row records it done; a fill done does
// nothing. owed first sets each progress row to owe every event of public.events
// (oweHistoryFills): the derivation copies the log with the triggers of events off, after Migrate
// wrote each row over an empty log. Otherwise each owed row keeps what Migrate wrote but its
// migration_xid, which it sets to 0 for the reason oweHistoryFills gives.
func fillAsOfCorpusHistories(t *testing.T, database *store.Store, owed bool) {
	t.Helper()
	started := time.Now()
	if owed {
		oweHistoryFills(t, database)
	} else {
		for _, entity := range store.HistoryEntities {
			if _, err := database.Pool.Exec(t.Context(), `update public.`+entity+`_history_fill set migration_xid = '0'::xid8 where not done`); err != nil {
				t.Fatalf("let the %s history fill wait for no transaction: %v", entity, err)
			}
		}
	}
	gate := store.NewHistoryGate()
	for _, entity := range store.HistoryEntities {
		if err := database.FillHistory(t.Context(), entity, gate, store.HistoryFillOptions{}); err != nil {
			t.Fatalf("fill the %s history of the copy: %v", entity, err)
		}
	}
	t.Logf("filled the %d typed histories from the copy's events in %v", len(store.HistoryEntities), time.Since(started).Round(time.Millisecond))
}

// readAsOfCorpusGate brings database's typed histories to what production serves once its fills
// are done, and reads them into gate as a serving process reads them when it starts
// (store.RunHistoryGate): it runs each fill the progress rows record owed, as a reused copy or a
// restored dump owes them (fillAsOfCorpusHistories), and vacuums each history those fills wrote, as
// deriveAsOfCorpusWith vacuums the ones it fills. It fails t unless every fill then reads done.
func readAsOfCorpusGate(t *testing.T, database *store.Store, gate *store.HistoryGate) {
	t.Helper()
	before, err := database.ReadHistoryDone(t.Context())
	if err != nil {
		t.Fatalf("read the history fills' progress rows: %v", err)
	}
	if before != store.AllHistoriesDone {
		fillAsOfCorpusHistories(t, database, false)
		for _, entity := range store.HistoryEntities {
			if before.Of(entity) {
				continue
			}
			if _, err := database.Pool.Exec(t.Context(), "vacuum analyze public."+entity+"_history"); err != nil {
				t.Fatalf("vacuum public.%s_history: %v", entity, err)
			}
		}
	}
	readHistoryGate(t, database, gate)
	if done := gate.Done(); done != store.AllHistoriesDone {
		t.Fatalf("the history fills ran, and the progress rows read the fills %012b done, want every one (%012b)", done, store.AllHistoriesDone)
	}
}

// readHistoryGate reads database's history fills' progress rows into gate, as a serving process
// reads them when it starts (store.RunHistoryGate).
func readHistoryGate(t *testing.T, database *store.Store, gate *store.HistoryGate) {
	t.Helper()
	done, err := database.ReadHistoryDone(t.Context())
	if err != nil {
		t.Fatalf("read the history fills' progress rows: %v", err)
	}
	gate.MarkDone(done)
}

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
