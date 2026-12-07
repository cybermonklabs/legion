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

// The current build's create with DISPATCH_CREATE_INDEX_DEFERRAL=on leaves its spec's create debt
// owed while the previous build indexes the version first, and a current process booted with the
// setting off, as a release rolled back to off would boot, still pays that debt and appends its
// settlement event: the setting gates only the deferral, never a debt's payment.
func TestNewCreateKeepsIndexSettlementOwedAfterThePreviousBuildIndexesIt(t *testing.T) {
	builds := newTwoBuilds(t)
	ctx := testwait.Context(t)
	unhold := holdWorkerLeases(t, "created spec index", builds.database, []string{docs.BlockIndexLease})
	defer unhold()
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, map[string]string{"DISPATCH_CREATE_INDEX_DEFERRAL": "on"})
	project := uniqueProjectKey(t, "SETL")
	previous.createProject(t, project, "Two builds settle spec references")
	target, _ := previous.createIssueIn(t, project, "The target issue", "Context.")
	markdown := "# Settlement fixture\n\nSee dispatch://" + target + ".\n"
	oldKey, oldSpec := previous.createIssueIn(t, project, "Create through the previous build", markdown)
	key, spec := current.createIssueIn(t, project, "Create through the current build", markdown)
	current.call(t, http.MethodPost, "/api/v1/issues/"+target+"/comments", `{"body":"Advance the mention cursor."}`, http.StatusCreated)
	var cursor int64
	if err := builds.database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	requireCreatedSpecMentionPages(t, previous, key, target, cursor, 0, false)
	requireCreatedSpecMentionPages(t, current, key, target, cursor, 0, false)
	pool := builds.database.Pool
	state := func(id string) (version *int, owed bool, rule int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			select version, create_owed_at is not null, store_owed_rule from document_block_versions where artifact_id = $1
		`, id).Scan(&version, &owed, &rule); err != nil {
			t.Fatalf("read the block index of %s: %v", id, err)
		}
		return
	}
	if v, owed, rule := state(spec); v != nil || !owed || rule != refs.BlockIndexMarkingRule {
		t.Fatalf("current build's create starts at %v with create debt %v at rule %d", v, owed, rule)
	}
	oldVersion, previousDefers, _ := state(oldSpec)
	if !previousDefers && (oldVersion == nil || *oldVersion != 1) {
		t.Fatalf("previous build's create starts at %v with no create debt; want it indexed inline", oldVersion)
	}
	var want string
	if !previousDefers {
		// Take the oracle before releasing the lease: only the previous build's create
		// transaction can have written this index.
		want = twoBuildSpecIndex(t, builds, oldKey, oldSpec, false, false)
	}
	stop(t, current)
	unhold()
	testwait.Eventually(t, "the previous process to index the version first", func() bool {
		version, owed, rule := state(spec)
		return version != nil && *version == 1 && owed == !previousDefers && rule == refs.BlockIndexMarkingRule
	})
	eventCount := func(key string) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2`, key, docs.ReferencesIndexedEvent).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if !previousDefers && eventCount(key) != 0 {
		t.Fatal("the previous release appended a settlement event")
	}
	tupleLog := func() string {
		t.Helper()
		var log string
		if err := pool.QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(g) order by seq), '[]')::text
			from graph_tuples g where from_kind = 'block' and starts_with(from_id, $1 || '/spec#')`, key).Scan(&log); err != nil {
			t.Fatal(err)
		}
		return log
	}
	beforeSettlement := tupleLog()
	// Booted with the setting unset, off: the debt the create left is paid all the same.
	current = builds.startCurrent(t, nil)
	testwait.Eventually(t, "the current build to clear the mark and report the reference", func() bool {
		version, owed, _ := state(spec)
		return version != nil && *version == 1 && !owed && eventCount(key) == 1
	})
	if !previousDefers && eventCount(oldKey) != 0 {
		t.Fatal("the current build appended a settlement event for a spec indexed inline by the previous release")
	}
	if previousDefers {
		// This lane also runs with two copies of the current build.
		testwait.Eventually(t, "the other create to settle in the same-build lane", func() bool {
			version, owed, _ := state(oldSpec)
			return version != nil && *version == 1 && !owed && eventCount(oldKey) == 1
		})
		want = twoBuildSpecIndex(t, builds, oldKey, oldSpec, true, true)
	}
	if got := twoBuildSpecIndex(t, builds, key, spec, true, previousDefers); got != want {
		t.Fatalf("restarted spec differs from the previous build's spec:\ngot  %s\nwant %s", got, want)
	}
	if after := tupleLog(); after != beforeSettlement {
		t.Fatalf("settling create debt rewrote the immutable graph log:\nbefore %s\nafter  %s", beforeSettlement, after)
	}
	var blocks, texts, docRefs, blockRefs, graphRefs, graphParents int
	if err := pool.QueryRow(ctx, `
		with created as (select id from events where issue_key = $2 and type = 'issue.created'),
		stamped as (select id from events where issue_key = $2 and type = $4 and payload->>'artifact_id' = $1::text)
		select (select count(*) from document_blocks where artifact_id = $1::text::uuid),
		       (select count(*) from document_block_texts where artifact_id = $1::text::uuid and version = 1),
		       (select count(*) from refs, stamped where from_kind = 'artifact' and from_id = $1 and to_id = $3 and source_seq = stamped.id and excerpt_version = 1),
		       (select count(*) from block_refs, stamped where artifact_id = $1::text::uuid and to_id = $3 and source_seq = stamped.id),
		       (select count(*) from graph_tuples, created where from_kind = 'block' and starts_with(from_id, $2 || '/spec#') and to_id = $3 and kind = 'mentions' and source_event = created.id and asserted),
		       (select count(*) from graph_tuples, created where from_kind = 'block' and starts_with(from_id, $2 || '/spec#') and kind = 'part_of' and source_event = created.id and asserted)
	`, spec, key, target, docs.ReferencesIndexedEvent).Scan(&blocks, &texts, &docRefs, &blockRefs, &graphRefs, &graphParents); err != nil {
		t.Fatal(err)
	}
	if blocks != 2 || texts != 2 || docRefs != 1 || blockRefs != 1 || graphRefs != 1 || graphParents != 2 {
		t.Fatalf("settled spec has blocks=%d texts=%d refs=%d block_refs=%d graph_refs=%d graph_parents=%d; want 2, 2, 1, 1, 1, 2 with the expected stamp and create cause", blocks, texts, docRefs, blockRefs, graphRefs, graphParents)
	}
	var payload string
	if err := pool.QueryRow(ctx, `
		select (payload->'references_changed')::text from events
		where issue_key = $1 and type = $2 and payload->>'artifact_id' = $3
	`, key, docs.ReferencesIndexedEvent, spec).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(`[{"id": %q, "kind": "issue"}]`, target); payload != want {
		t.Fatalf("settlement names %s, want %s", payload, want)
	}
	var stamp int64
	if err := pool.QueryRow(ctx, `select id from events where issue_key = $1 and type = $2 and payload->>'artifact_id' = $3`,
		key, docs.ReferencesIndexedEvent, spec).Scan(&stamp); err != nil || stamp <= cursor {
		t.Fatalf("settlement stamp %d (%v), want it after cursor %d", stamp, err, cursor)
	}
	requireCreatedSpecMentionPages(t, previous, key, target, cursor, stamp, true)
	requireCreatedSpecMentionPages(t, current, key, target, cursor, stamp, true)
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
			t.Errorf("mention through %d present=%t; want it visible only from settlement %d", through, found, stamp)
		}
	}
}

// twoBuildSpecIndex compares both creates' stored projections. Blocks in this fixture have
// distinct texts, so use those in place of block IDs. Both specs cite the same issue.
func twoBuildSpecIndex(t *testing.T, builds *twoBuilds, key, spec string, stampedBySettlement, tuplesStampedBySettlement bool) string {
	t.Helper()
	var snapshot string
	if err := builds.database.Pool.QueryRow(testwait.Context(t), `
		with created as (select id, case when $4 then
			(select id from events where issue_key = $2 and type = $3 and payload->>'artifact_id' = $1::text)
			else id end as stamp, case when $5 then
			(select id from events where issue_key = $2 and type = $3 and payload->>'artifact_id' = $1::text)
			else id end as tuple_stamp from events where issue_key = $2 and type = 'issue.created'),
		blocks as (select * from document_blocks where artifact_id = $1::text::uuid),
		tuples as (
			select jsonb_build_array(b.excerpt, g.kind, g.to_kind,
				case when g.to_id = $2 || '/spec' then '$spec' else coalesce(dst.excerpt, g.to_id) end,
				g.asserted, g.source_event = created.id,
				case when g.legacy_source_seq is not null then g.legacy_source_seq = created.tuple_stamp end) as fact
			from graph_tuples g join blocks b on g.from_id = b.node_id
			left join blocks dst on g.to_kind = 'block' and g.to_id = dst.node_id
			cross join created where g.from_kind = 'block'
		)
		select jsonb_build_object(
			'version', (select jsonb_build_array(version, store_version) from document_block_versions where artifact_id = $1::text::uuid),
			'indexed_versions', (select jsonb_agg(version order by version) from document_indexed_versions where artifact_id = $1::text::uuid),
			'blocks', (select jsonb_agg(jsonb_build_array(b.type, b.excerpt, b.text_sha256, b.changed_version, p.excerpt) order by b.excerpt)
			           from blocks b left join blocks p on p.block_id = b.parent_block_id),
			'texts', (select jsonb_agg(jsonb_build_array(b.excerpt, bt.version, bt.text) order by b.excerpt, bt.version)
			          from document_block_texts bt join blocks b using (artifact_id, block_id)),
			'refs', (select jsonb_agg(jsonb_build_array(r.to_kind, r.to_id, r.kind, b.excerpt,
			              r.excerpt_text, r.excerpt_version, r.source_seq = created.stamp) order by r.to_kind, r.to_id, r.kind)
			         from refs r left join blocks b on b.block_id = r.excerpt_block_id
			         cross join created where r.from_kind = 'artifact' and r.from_id = $1),
			'block_refs', (select jsonb_agg(jsonb_build_array(b.excerpt, r.to_kind, r.to_id, r.kind,
			                    r.created_version, r.source_seq = created.stamp) order by b.excerpt, r.to_kind, r.to_id, r.kind)
			               from block_refs r join blocks b using (artifact_id, block_id) cross join created),
			'graph_nodes', (select jsonb_agg(jsonb_build_array(b.excerpt, n.supertag, n.state, n.visibility, n.source_event = created.id) order by b.excerpt)
			                from graph_nodes n join blocks b on n.id = b.node_id cross join created where n.kind = 'block'),
			'graph_tuples', (select jsonb_agg(fact order by fact) from tuples)
		)::text
	`, spec, key, docs.ReferencesIndexedEvent, stampedBySettlement, tuplesStampedBySettlement).Scan(&snapshot); err != nil {
		t.Fatalf("read the spec index for %s: %v", key, err)
	}
	return snapshot
}

func requireCreatedSpecMentionPages(t *testing.T, process *dispatchProcess, key, target string, cursor, stamp int64, want bool) {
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
