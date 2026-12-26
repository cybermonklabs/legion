package api

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var asOfCorpusDerived = func() []string {
	tables := []string{
		"projects", "issues", "artifacts", "artifact_versions", "artifact_version_counts", "document_search", "events",
		"issue_sessions", "asks", "comments", "messages",
	}
	for _, entity := range store.HistoryEntities {
		tables = append(tables, entity+"_history")
	}
	return tables
}()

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

func deriveAsOfCorpusWith(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, statements); err != nil {
		t.Fatalf("derive the present tables from the copy: %v", err)
	}
	t.Logf("derived the present tables from corpus.events in %v", time.Since(started).Round(time.Millisecond))
	fillAsOfCorpusHistories(t, database)
	started = time.Now()
	for _, table := range asOfCorpusDerived {
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze public."+table); err != nil {
			t.Fatalf("vacuum public.%s: %v", table, err)
		}
	}
	t.Logf("vacuumed the derived tables in %v", time.Since(started).Round(time.Millisecond))
}

func fillAsOfCorpusHistories(t *testing.T, database *store.Store) {
	t.Helper()
	started := time.Now()
	oweHistoryFills(t, database)
	gate := store.NewHistoryGate()
	for _, entity := range store.HistoryEntities {
		if err := database.FillHistory(t.Context(), entity, gate, store.HistoryFillOptions{}); err != nil {
			t.Fatalf("fill the %s history of the copy: %v", entity, err)
		}
	}
	t.Logf("filled the %d typed histories from the copy's events in %v", len(store.HistoryEntities), time.Since(started).Round(time.Millisecond))
}

func fillReusedAsOfCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	started := time.Now()
	written, err := database.FillIssueSessions(t.Context())
	if err != nil {
		t.Fatalf("fill issue_sessions on the copy an earlier run derived: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze public.issue_sessions"); err != nil {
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
