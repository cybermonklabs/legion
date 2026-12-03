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
	project := uniqueProjectKey(t, "SETTLE")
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
	stop(t, current)
	unhold()
	testwait.Eventually(t, "the previous process to index the version first", func() bool {
		version, owed, rule := state(spec)
		return version != nil && *version == 1 && owed == !previousDefers && rule == refs.BlockIndexMarkingRule
	})
	eventCount := func(key string) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2`, key, docs.CreatedSpecIndexEvent).Scan(&count); err != nil {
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
	var blocks, texts, docRefs, blockRefs, graphRefs, graphParents int
	if err := pool.QueryRow(ctx, `
		with created as (select id from events where issue_key = $2 and type = 'issue.created')
		select (select count(*) from document_blocks where artifact_id = $1::text::uuid),
		       (select count(*) from document_block_texts where artifact_id = $1::text::uuid and version = 1),
		       (select count(*) from refs, created where from_kind = 'artifact' and from_id = $1 and to_id = $3 and source_seq = created.id and excerpt_version = 1),
		       (select count(*) from block_refs, created where artifact_id = $1::text::uuid and to_id = $3 and source_seq = created.id),
		       (select count(*) from graph_tuples, created where from_kind = 'block' and starts_with(from_id, $2 || '/spec#') and to_id = $3 and kind = 'mentions' and source_event = created.id and asserted),
		       (select count(*) from graph_tuples, created where from_kind = 'block' and starts_with(from_id, $2 || '/spec#') and kind = 'part_of' and source_event = created.id and asserted)
	`, spec, key, target).Scan(&blocks, &texts, &docRefs, &blockRefs, &graphRefs, &graphParents); err != nil {
		t.Fatal(err)
	}
	if blocks != 2 || texts != 2 || docRefs != 1 || blockRefs != 1 || graphRefs != 1 || graphParents != 2 {
		t.Fatalf("settled spec has blocks=%d texts=%d refs=%d block_refs=%d graph_refs=%d graph_parents=%d; want 2, 2, 1, 1, 1, 2 with the create's stamp", blocks, texts, docRefs, blockRefs, graphRefs, graphParents)
	}
	var payload string
	if err := pool.QueryRow(ctx, `
		select (payload->'references_changed')::text from events
		where issue_key = $1 and type = $2 and payload->>'artifact_id' = $3
	`, key, docs.CreatedSpecIndexEvent, spec).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(`[{"id": %q, "kind": "issue"}]`, target); payload != want {
		t.Fatalf("settlement names %s, want %s", payload, want)
	}
}
