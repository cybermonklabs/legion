//go:build twobuild

package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNewCreateKeepsIndexSettlementOwedAfterThePreviousBuildIndexesIt(t *testing.T) {
	builds := newTwoBuilds(t)
	ctx := testwait.Context(t)
	leases := storetest.Leases(t, builds.database.Pool)
	entered, release, done := make(chan bool, 1), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		if !duty.Exclusive(ctx, nil, leases, docs.BlockIndexLease, time.Time{}, 0, func(context.Context) {
			entered <- true
			select {
			case <-release:
			case <-ctx.Done():
			}
		}) {
			select {
			case entered <- false:
			default:
			}
		}
	}()
	unhold := sync.OnceFunc(func() { close(release); <-done })
	defer unhold()
	if !testwait.Receive(t, "the test to hold the block-index lease", entered) {
		t.Fatal("could not hold the block-index lease")
	}
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "SETL")
	previous.createProject(t, project, "Two builds settle spec references")
	target, _ := previous.createIssueIn(t, project, "The target issue", "Context.")
	markdown := "# Settlement fixture\n\nSee dispatch://" + target + ".\n"
	oldKey, oldSpec := previous.createIssueIn(t, project, "Create through the previous build", markdown)
	key, spec := current.createIssueIn(t, project, "Create through the current build", markdown)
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
		want = twoBuildSpecIndex(t, builds, oldKey, oldSpec, false)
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
	builds.startCurrent(t, nil)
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
		want = twoBuildSpecIndex(t, builds, oldKey, oldSpec, true)
	}
	if got := twoBuildSpecIndex(t, builds, key, spec, previousDefers); got != want {
		t.Fatalf("restarted spec differs from the previous build's spec:\ngot  %s\nwant %s", got, want)
	}
	var blocks, texts, docRefs, blockRefs, graphRefs, graphParents int
	if err := pool.QueryRow(ctx, `
		with created as (select id from events where issue_key = $2 and type = 'issue.created'),
		stamped as (select case when $5 then
			(select id from events where issue_key = $2 and type = $4 and payload->>'artifact_id' = $1::text)
			else id end as id from created)
		select (select count(*) from document_blocks where artifact_id = $1::text::uuid),
		       (select count(*) from document_block_texts where artifact_id = $1::text::uuid and version = 1),
		       (select count(*) from refs, stamped where from_kind = 'artifact' and from_id = $1 and to_id = $3 and source_seq = stamped.id and excerpt_version = 1),
		       (select count(*) from block_refs, stamped where artifact_id = $1::text::uuid and to_id = $3 and source_seq = stamped.id),
		       (select count(*) from graph_tuples, created where from_kind = 'block' and starts_with(from_id, $2 || '/spec#') and to_id = $3 and kind = 'mentions' and source_event = created.id and asserted),
		       (select count(*) from graph_tuples, created where from_kind = 'block' and starts_with(from_id, $2 || '/spec#') and kind = 'part_of' and source_event = created.id and asserted)
	`, spec, key, target, docs.ReferencesIndexedEvent, previousDefers).Scan(&blocks, &texts, &docRefs, &blockRefs, &graphRefs, &graphParents); err != nil {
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
}

// twoBuildSpecIndex compares both creates' stored projections. Blocks in this fixture have
// distinct texts, so use those in place of block IDs. Both specs cite the same issue.
func twoBuildSpecIndex(t *testing.T, builds *twoBuilds, key, spec string, stampedBySettlement bool) string {
	t.Helper()
	var snapshot string
	if err := builds.database.Pool.QueryRow(testwait.Context(t), `
		with created as (select id, case when $4 then
			(select id from events where issue_key = $2 and type = $3 and payload->>'artifact_id' = $1::text)
			else id end as stamp from events where issue_key = $2 and type = 'issue.created'),
		blocks as (select * from document_blocks where artifact_id = $1::text::uuid),
		tuples as (
			select jsonb_build_array(b.excerpt, g.kind, g.to_kind,
				case when g.to_id = $2 || '/spec' then '$spec' else coalesce(dst.excerpt, g.to_id) end,
				g.asserted, g.source_event = created.id,
				case when g.legacy_source_seq is not null then g.legacy_source_seq = created.stamp end) as fact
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
	`, spec, key, docs.ReferencesIndexedEvent, stampedBySettlement).Scan(&snapshot); err != nil {
		t.Fatalf("read the spec index for %s: %v", key, err)
	}
	return snapshot
}
