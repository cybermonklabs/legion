//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A spec past the inline block bound owes its first index without any create setting. Both
// builds read a later comment's mention before the current build alone pays that index. The
// first-index event must make the new block mention visible past that cursor to both builds,
// through both routes, without replacing the version event as the graph facts' cause. A real
// rebuild must keep the first-index event and the mention's stamp rather than announce it again.
func TestTwoBuildsReadAMentionFirstIndexedAfterTheirCursors(t *testing.T) {
	builds := newTwoBuilds(t)
	ctx := testwait.Context(t)
	// The forms drains can also call indexOwedDocument. Keep them and the excerpt drain held
	// throughout, so releasing the block-index lease admits only the production block-index pass.
	releaseForms := holdWorkerLeases(t, "late-index mention forms", builds.database,
		append([]string{docs.ReferenceExcerptLease}, formsLeases...))
	defer releaseForms()
	releaseIndex := holdWorkerLeases(t, "late-index mention", builds.database, []string{docs.BlockIndexLease})
	defer releaseIndex()
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "LATE")
	previous.createProject(t, project, "Two builds read late-index mentions")
	target, _ := previous.createIssueIn(t, project, "The mention target", "Context.")
	markdown := "# Late index fixture\n\nSee dispatch://" + target + ".\n\n" + largeListTail(excerptItemsOverBlockBound)
	key, spec := current.createIssueIn(t, project, "A spec past the inline block bound", markdown)
	// The list holds its own block and one paragraph per item, beside the heading and mention.
	wantBlocks := excerptItemsOverBlockBound + 3
	pool := builds.database.Pool
	var versionEvent int64
	if err := pool.QueryRow(ctx, `select id from events where issue_key = $1 and type = 'issue.created'`, key).Scan(&versionEvent); err != nil {
		t.Fatal(err)
	}
	type indexState struct {
		Version, StoreVersion, Rule, Events int
		Owed                                bool
	}
	state := func() indexState {
		t.Helper()
		var state indexState
		if err := pool.QueryRow(ctx, `
			select coalesce(version, 0), coalesce(store_version, 0), store_owed_rule, store_owed_at is not null,
			       (select count(*) from events where type = $2 and payload->>'artifact_id' = $1::text)
			from document_block_versions where artifact_id = $1::uuid
		`, spec, docs.ReferencesIndexedEvent).Scan(&state.Version, &state.StoreVersion, &state.Rule, &state.Owed, &state.Events); err != nil {
			t.Fatalf("read the block index of %s: %v", spec, err)
		}
		return state
	}
	if got := state(); got.Version != 0 || got.StoreVersion != 0 || !got.Owed || got.Rule != refs.BlockIndexMarkingRule || got.Events != 0 {
		t.Fatalf("the large create's index = %+v, want its first block index owed at rule %d with no first-index event", got, refs.BlockIndexMarkingRule)
	}
	var blocksBefore int
	if err := pool.QueryRow(ctx, `select count(*) from document_blocks where artifact_id = $1::uuid`, spec).Scan(&blocksBefore); err != nil {
		t.Fatal(err)
	}
	if blocksBefore != 0 {
		t.Fatalf("the large create wrote %d block rows before its first index, want none", blocksBefore)
	}
	var later model.Comment
	body := current.call(t, http.MethodPost, "/api/v1/issues/"+target+"/comments",
		jsonBody(t, map[string]string{"body": "Advance the mention cursor: dispatch://" + target + "."}), http.StatusCreated)
	if err := json.Unmarshal(body, &later); err != nil || later.ID == "" {
		t.Fatalf("read the later comment: %v: %s", err, body)
	}
	// events_start waits until this process's horizon covers every event committed before the
	// subscription. The unchanged paged reader below can then judge one whole since/after read.
	_ = previous.openLiveEvents(t).Close()
	_ = current.openLiveEvents(t).Close()
	cursor := lateIndexMentionCursor(t, previous, target, later.ID, versionEvent)
	if other := lateIndexMentionCursor(t, current, target, later.ID, versionEvent); other != cursor {
		t.Fatalf("the builds read different mention cursors: previous=%d current=%d", cursor, other)
	}
	requireLateIndexMentionPages(t, previous, key, target, cursor, 0, false)
	requireLateIndexMentionPages(t, current, key, target, cursor, 0, false)

	// Stop the previous process before freeing the shared lease: either build can otherwise win
	// the first index. It starts again for the two real readers once the current pass has paid it.
	stop(t, previous)
	releaseIndex()
	awaitIndex := func() {
		t.Helper()
		testwait.Until(t, "the current build to pay the large version's block index exactly once", func() (withOutput[indexState], bool) {
			got := state()
			return readWith(got, current.Output), got.Version == 1 && got.StoreVersion == 1 && !got.Owed && got.Events == 1
		})
	}
	awaitIndex()
	releaseIndex = holdWorkerLeases(t, "paid late-index mention", builds.database, []string{docs.BlockIndexLease}, current)
	var stamp int64
	var onVersionStream bool
	var payload []byte
	if err := pool.QueryRow(ctx, `
		select id, issue_key = $2 and artifact_id is null and project_key is null, payload
		from events where type = $3 and payload->>'artifact_id' = $1
	`, spec, key, docs.ReferencesIndexedEvent).Scan(&stamp, &onVersionStream, &payload); err != nil {
		t.Fatal(err)
	}
	if stamp <= cursor || !onVersionStream {
		t.Fatalf("first-index event %d on the version's stream=%t, want it after cursor %d (version event %d)", stamp, onVersionStream, cursor, versionEvent)
	}
	var changes model.ReferenceChangesPayload
	if err := json.Unmarshal(payload, &changes); err != nil {
		t.Fatal(err)
	}
	if got := changes.ReferencesChanged; len(got) != 1 || got[0].Kind != "issue" || got[0].ID != target {
		t.Errorf("first-index references_changed = %+v, want only issue %s", got, target)
	}
	var blocks, texts, indexed, docRefs, blockRefs, graphRefs, graphParents, graphNodes int
	if err := pool.QueryRow(ctx, `
		select (select count(*) from document_blocks where artifact_id = $1::text::uuid),
		       (select count(*) from document_block_texts where artifact_id = $1::text::uuid and version = 1),
		       (select count(*) from document_indexed_versions where artifact_id = $1::text::uuid and version = 1),
		       (select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $3
		          and source_seq = $4 and excerpt_version = 1),
		       (select count(*) from block_refs where artifact_id = $1::text::uuid and kind = 'mentions' and to_kind = 'issue' and to_id = $3
		          and created_version = 1 and source_seq = $5 and node_kind = 'block'),
		       (select count(*) from graph_tuples where from_kind = 'block' and starts_with(from_id, $2 || '/spec#')
		          and kind = 'mentions' and to_kind = 'issue' and to_id = $3 and asserted and source_event = $4 and legacy_source_seq = $5),
		       (select count(*) from graph_tuples where from_kind = 'block' and starts_with(from_id, $2 || '/spec#')
		          and kind = 'part_of' and asserted and source_event = $4),
		       (select count(*) from graph_nodes n join document_blocks b on n.kind = 'block' and n.id = b.node_id
		          where b.artifact_id = $1::text::uuid and n.supertag = 'block' and n.state = 'live' and n.source_event = $4)
	`, spec, key, target, versionEvent, stamp).Scan(&blocks, &texts, &indexed, &docRefs, &blockRefs, &graphRefs, &graphParents, &graphNodes); err != nil {
		t.Fatal(err)
	}
	if blocks != wantBlocks || texts != wantBlocks || indexed != 1 || docRefs != 1 || blockRefs != 1 || graphRefs != 1 || graphParents != wantBlocks || graphNodes != wantBlocks {
		t.Errorf("late index has blocks=%d texts=%d indexed=%d refs=%d block_refs=%d graph_refs=%d graph_parents=%d graph_nodes=%d; want %d, %d, 1, 1, 1, 1, %d, %d with the version cause and first-index stamp",
			blocks, texts, indexed, docRefs, blockRefs, graphRefs, graphParents, graphNodes, wantBlocks, wantBlocks, wantBlocks, wantBlocks)
	}
	for _, through := range []int64{cursor, stamp - 1, stamp} {
		edges, err := refs.Edges(ctx, pool, model.Actor{Kind: "user", ID: dispatchTestLogin}, refs.Query{
			Direction: "in", Kind: "issue", ID: target, Kinds: []string{"mentions"}, Since: &cursor, Through: &through,
		})
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, edge := range edges {
			if edge.Node.Kind == "block" && strings.HasPrefix(edge.Node.ID, key+"/spec#") {
				found = true
			}
		}
		if found != (through >= stamp) {
			t.Errorf("mention through %d present=%t; want it visible only from first index %d", through, found, stamp)
		}
	}

	// Exercise the supported operator writer, not a SQL mark: it leaves this already indexed
	// version owed again. Keep the previous process stopped so only the current build can pay it.
	type tuplePosition struct {
		Count int
		Last  int64
	}
	tupleLog := func() tuplePosition {
		t.Helper()
		var position tuplePosition
		if err := pool.QueryRow(ctx, `select count(*), coalesce(max(seq), 0) from graph_tuples
			where from_kind = 'block' and starts_with(from_id, $1 || '/spec#')`, key).Scan(&position.Count, &position.Last); err != nil {
			t.Fatal(err)
		}
		return position
	}
	beforeRebuild := tupleLog()
	operator := excerptSide{name: builds.currentName(), binary: builds.binary, databaseURL: builds.databaseURL(t)}
	t.Logf("current rebuild-refs: %s", strings.TrimSpace(operator.rebuildRefs(t)))
	if got := state(); got.Version != 0 || !got.Owed || got.Events != 1 {
		t.Fatalf("rebuilt index = %+v, want the already indexed version owed with its one first-index event", got)
	}
	releaseIndex()
	awaitIndex()
	holdWorkerLeases(t, "rebuilt late-index mention", builds.database, []string{docs.BlockIndexLease}, current)
	if after := tupleLog(); after != beforeRebuild {
		t.Errorf("rebuilding the indexed version appended graph facts: before=%+v after=%+v", beforeRebuild, after)
	}
	var rebuiltStamp int64
	if err := pool.QueryRow(ctx, `select id from events where type = $1 and payload->>'artifact_id' = $2`, docs.ReferencesIndexedEvent, spec).Scan(&rebuiltStamp); err != nil {
		t.Fatal(err)
	}
	if rebuiltStamp != stamp {
		t.Errorf("rebuild replaced first-index event %d with %d", stamp, rebuiltStamp)
	}

	previous = builds.startPrevious(t, nil)
	_ = previous.openLiveEvents(t).Close()
	_ = current.openLiveEvents(t).Close()
	t.Logf("both builds read the block mention of %s after cursor %d at first-index event %d", key, cursor, stamp)
	requireLateIndexMentionPages(t, previous, key, target, cursor, stamp, true)
	requireLateIndexMentionPages(t, current, key, target, cursor, stamp, true)
}

// lateIndexMentionCursor reads both real feeds as clients do before the first index. The later
// comment's block must advance both cursors past the event that recorded the spec's version.
func lateIndexMentionCursor(t *testing.T, process *dispatchProcess, target, comment string, older int64) int64 {
	t.Helper()
	var cursor int64
	for _, version := range []int{1, 2} {
		var highest, commentStamp int64
		for offset := 0; ; offset++ {
			path := fmt.Sprintf("/api/v1/references?to=%s&since=%d", url.QueryEscape("dispatch://"+target), 0)
			if version == 2 {
				path = fmt.Sprintf("/api/v2/references?to=%s&after=%d&limit=1&offset=%d", url.QueryEscape("dispatch://"+target), 0, offset)
			}
			body := process.call(t, http.MethodGet, path, "", http.StatusOK)
			var page struct{ Edges, Items []model.GraphEdge }
			if err := json.Unmarshal(body, &page); err != nil {
				t.Fatalf("read %s: %v: %s", path, err, body)
			}
			edges := page.Edges
			if version == 2 {
				edges = page.Items
			}
			for _, edge := range edges {
				if edge.SourceSeq == nil {
					continue
				}
				highest = max(highest, *edge.SourceSeq)
				if edge.Node.Kind == "block" && edge.Node.Parent != nil && edge.Node.Parent.Kind == "comment" && edge.Node.Parent.ID == comment {
					commentStamp = max(commentStamp, *edge.SourceSeq)
				}
			}
			if version == 1 || len(edges) == 0 {
				break
			}
		}
		if highest <= older || commentStamp != highest || version == 2 && highest != cursor {
			t.Fatalf("v%d mention cursor=%d comment=%d, want the later comment past version event %d and the same cursor on both routes (v1=%d)", version, highest, commentStamp, older, cursor)
		}
		cursor = highest
	}
	return cursor
}

func requireLateIndexMentionPages(t *testing.T, process *dispatchProcess, key, target string, cursor, stamp int64, want bool) {
	t.Helper()
	type mention struct {
		Kind      string                    `json:"kind"`
		SourceSeq *int64                    `json:"source_seq"`
		Node      struct{ Kind, ID string } `json:"node"`
	}
	for _, version := range []int{1, 2} {
		found := 0
		for offset := 0; ; offset++ {
			path := fmt.Sprintf("/api/v1/references?to=%s&since=%d", url.QueryEscape("dispatch://"+target), cursor)
			if version == 2 {
				path = fmt.Sprintf("/api/v2/references?to=%s&after=%d&limit=1&offset=%d", url.QueryEscape("dispatch://"+target), cursor, offset)
			}
			body := process.call(t, http.MethodGet, path, "", http.StatusOK)
			var page struct{ Edges, Items []mention }
			if err := json.Unmarshal(body, &page); err != nil {
				t.Fatalf("read %s: %v: %s", path, err, body)
			}
			edges := page.Edges
			if version == 2 {
				edges = page.Items
			}
			for _, edge := range edges {
				if edge.Node.Kind == "block" && strings.HasPrefix(edge.Node.ID, key+"/spec#") {
					found++
					if !want || edge.Kind != "mentions" || edge.SourceSeq == nil || *edge.SourceSeq != stamp {
						t.Errorf("%s answered %+v, want the mention at settlement %d (present=%t)", path, edge, stamp, want)
					}
				}
			}
			if version == 1 || len(edges) == 0 {
				break
			}
		}
		expected := 0
		if want {
			expected = 1
		}
		if found != expected {
			t.Errorf("v%d mention feed after %d found %d blocks of %s, want %d", version, cursor, found, key, expected)
		}
	}
}
