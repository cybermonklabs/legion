package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/upkeep"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func restartWindowMembershipRepair(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	changed, err := database.Pool.Exec(ctx, `update embedding_window_membership_repair
		set writers_drained_at = default, seed_kind = default, after_id = default, completed_at = default
		where id and completed_at is not null`)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("return the server's completed membership repair to its start: changed %d rows: %v", changed.RowsAffected(), err)
	}
}

// TestOneServersOwnLoopCorrectsStaleWindowCovers: the server under test also takes the older search
// upkeep's columns out of embeddings, before or after its repair, so no comparison of a row holds them.
func TestOneServersOwnLoopCorrectsStaleWindowCovers(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	env := startAzureEmbeddingsFake(t).settings("embed-x")
	env["DISPATCH_TEST_LEASE_INTERVAL"] = "2s"
	start := func(label string) *dispatchProcess {
		t.Helper()
		p := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: env})
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("%s (%s):\n%s", dispatchOutputHeading, label, p.Output.String())
			}
		})
		p.waitHealthy(t)
		return p
	}

	writer := start("the server that wrote the document")
	writer.createProject(t, "COVER", "Window covers")
	openings := []string{"The river rises in spring.", "The bridge opens at noon.", "The ferry leaves at dusk."}
	var spec strings.Builder
	for i, opening := range openings {
		fmt.Fprintf(&spec, "## Part %d\n\n%s\n\nPart %d ends here.\n\n", i+1, opening, i+1)
	}
	_, document := writer.createIssueIn(t, "COVER", "Correct stale covers", spec.String())
	const (
		repaired    = `select completed_at is not null from embedding_window_membership_repair where id`
		nothingOwed = `select not exists (select from embedding_queue)
			and not exists (select from embedding_window_membership_owed)
			and not exists (select from document_block_versions where windows_owed_at is not null)`
		settled = nothingOwed + `
			and (select marking and activated_at is not null from search_upkeep_state where id)
			and exists (select from document_block_versions where artifact_id = $1::uuid
				and version > 0 and store_version = version and store_owed_at is null)
			and not exists (select from search_upkeep_marks where source = any($2))
			and not exists (select from block_grammar_owed)
			and not exists (select from refs_grammar_owed)
			and not exists (select from doc_settlements_pending)`
	)
	upkeepWaitFor(t, database, "the first server to complete its membership repair", repaired)
	upkeepWaitFor(t, database, "the first server to window and embed the document", settled, document, upkeep.OwnSources)
	writer.Terminate(t)
	writer.WaitExit(t, "SIGTERM")

	right := map[string][]string{}
	parts, err := database.Pool.Query(ctx, `with parts as (
			select block_id, position, count(*) filter (where type = 'heading') over (order by position) as part
			from document_blocks where artifact_id = $1::uuid
		)
		select $1::uuid::text || '#' || (array_agg(block_id order by position))[1], array_agg(block_id order by position)
		from parts group by part`, document)
	if err != nil {
		t.Fatalf("read the blocks of each part of the document: %v", err)
	}
	defer parts.Close()
	for parts.Next() {
		var id string
		var blocks []string
		if err := parts.Scan(&id, &blocks); err != nil {
			t.Fatalf("scan the blocks of a part of the document: %v", err)
		}
		right[id] = blocks
	}
	if err := parts.Err(); err != nil {
		t.Fatalf("read the blocks of each part of the document: %v", err)
	}

	type windowRow struct {
		covers              []string
		text, rest, version string
		current             bool
	}
	readWindows := func() map[string]windowRow {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select e.id, e.covers, e.text_snapshot, (to_jsonb(e) - $2::text[])::text,
			e.ctid::text || ' ' || e.xmin::text,
			e.embedding is not null and e.embedded_hash is not distinct from e.content_hash
				and e.content_hash = encode(sha256(convert_to(e.text_snapshot, 'UTF8')), 'hex')
			from embeddings e where e.kind = 'document_block' and split_part(e.id, '#', 1) = $1::uuid::text`, document,
			[]string{"covers", "next_attempt_at", "attempt_count", "confirmed_failures", "dead", "dead_model"})
		if err != nil {
			t.Fatalf("read the document's windows: %v", err)
		}
		defer rows.Close()
		windows := map[string]windowRow{}
		for rows.Next() {
			var id string
			var row windowRow
			if err := rows.Scan(&id, &row.covers, &row.text, &row.rest, &row.version, &row.current); err != nil {
				t.Fatalf("scan a window of the document: %v", err)
			}
			windows[id] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the document's windows: %v", err)
		}
		return windows
	}
	coversOf := func(windows map[string]windowRow) map[string][]string {
		covers := map[string][]string{}
		for id, row := range windows {
			covers[id] = row.covers
		}
		return covers
	}

	built := readWindows()
	if got := coversOf(built); len(right) != len(openings) || !maps.EqualFunc(got, right, slices.Equal) {
		t.Fatalf("the settled windows cover %q, want one window for each of the document's %d parts: %q", got, len(openings), right)
	}
	stale := ""
	for id, row := range built {
		if !row.current {
			t.Fatalf("the settled window %s holds no vector of its text %q", id, row.text)
		}
		if strings.Contains(row.text, openings[1]) {
			stale = id
		}
	}
	if stale == "" {
		t.Fatalf("no settled window holds %q", openings[1])
	}
	staleCovers := slices.Clone(right[stale])
	staleCovers[len(staleCovers)-1] = "a-block-the-document-does-not-hold"
	changed, err := database.Pool.Exec(ctx, `update embeddings set covers = $2
		where kind = 'document_block' and id = $1`, stale, staleCovers)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("give window %s stale covers: changed %d rows: %v", stale, changed.RowsAffected(), err)
	}
	restartWindowMembershipRepair(ctx, t, database)
	if !upkeepSQLBool(t, database, settled, document, upkeep.OwnSources) || upkeepSQLBool(t, database, repaired) {
		t.Fatal("before the server under test starts, the database holds other owed work or its membership repair is complete")
	}
	before := readWindows()

	start("the one server under test")
	upkeepWaitFor(t, database, "the one server's own loop to complete the membership repair", repaired)
	after := readWindows()
	if got := coversOf(after); !maps.EqualFunc(got, right, slices.Equal) {
		t.Fatalf("once the one server completed the membership repair, the windows cover %q, want the document's blocks %q", got, right)
	}
	for id, row := range after {
		if row.rest != before[id].rest {
			t.Errorf("the repair changed window %s beside its covers: it holds the text %q and a vector of it %t, want its row as it was with the text %q",
				id, row.text, row.current, before[id].text)
		}
		if id != stale && row.version != before[id].version {
			t.Errorf("window %s was already right and was written again: its ctid and xmin are %s, want %s", id, row.version, before[id].version)
		}
	}
	if !upkeepSQLBool(t, database, nothingOwed) {
		t.Error("the completed membership repair left an owner owed or a window queued")
	}
}
