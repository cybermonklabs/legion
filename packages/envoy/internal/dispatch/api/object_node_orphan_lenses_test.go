package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type lensedDocument struct {
	settle   settleRig
	document model.Artifact
	address  string
	lo, lp   lensInvoked
	fo       lensFinding
}

func newLensedDocument(t *testing.T, name string) lensedDocument {
	t.Helper()
	settle := newSettleRig(t)
	document := emptyDocument(t, settle.handler, settle.issue.Key, name)
	made := lensedDocument{settle: settle, document: document, address: "dispatch://" + settle.issue.Key + "/artifact/" + document.Slug}
	made.lo = settle.invoke(t, "alice's trade-off analysis LO on the document", settle.asAlice, map[string]any{
		"on": made.address, "kind": "trade-off", "findings": []string{"FO, the one finding of LO."},
	})
	made.fo = made.lo.Findings[0]
	made.lp = settle.invoke(t, "the second agent's lens LP on FO", settle.asSecond, map[string]any{
		"on": made.fo.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})
	return made
}

func (d lensedDocument) stood() []string {
	return []string{d.lo.Address, d.fo.Address, d.lp.Address}
}

func (d lensedDocument) readers() []lensReader {
	return []lensReader{{"alice", d.settle.asAlice, d.lo}, {"the second agent", d.settle.asSecond, d.lp}}
}

func (d lensedDocument) requireStaleBeforeTheSweep(t *testing.T) {
	t.Helper()
	requireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("before the orphan sweep of %s, %s answers %s to %s, want 404: the row %s LO recorded no longer stands at %s, so LO, FO and LP are stale",
			d.address, read, status, login, d.document.ID, d.address)
	}, d.readers()...)
}

func removeAsABuildStatingTheNodeGone(t *testing.T, database *store.Store, artifact model.Artifact) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		removal, err := deleteAsTheReleaseBefore(ctx, tx, artifact)
		if err != nil {
			return err
		}
		at, err := graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey)
		if err != nil {
			return err
		}
		gone := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, "", model.Actor{Kind: "user", ID: "alice"}, at)
		gone.State, gone.SourceEvent = graphstore.StateGone, removal
		return graphstore.Write(ctx, tx, []graphstore.Node{gone}, nil)
	}); err != nil {
		t.Fatalf("remove %s as a build stating its node gone does: %v", artifact.ID, err)
	}
}

func appendIssueEventDirectly(ctx context.Context, tx pgx.Tx, issue, eventType string, artifact model.Artifact) (int64, error) {
	payload, err := json.Marshal(map[string]any{"artifact": artifact})
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRow(ctx, `
		with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, next.last_seq, $2, '{"kind":"user","id":"alice"}', $3::jsonb, false from next
		returning id
	`, issue, eventType, payload).Scan(&id)
	return id, err
}

func sweepAsTheTick(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := context.Background()
	owed, err := graphcensus.OrphanedDocumentNodes(ctx, database.Pool, 1)
	if err != nil {
		t.Fatalf("read the orphaned document nodes: %v", err)
	}
	for _, ref := range owed {
		if err := graphcensus.StateOrphanedGone(ctx, database, ref); err != nil && !errors.Is(err, graphcensus.ErrNotOrphaned) {
			t.Fatalf("sweep the orphaned node of %s: %v", ref, err)
		}
	}
	stateStaleLensesGoneAsTheTick(t, database)
	return owed
}

func stateStaleLensesGoneAsTheTick(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := graphcensus.StateStaleLensesGone(context.Background(), database); err != nil {
		t.Fatalf("state the stale lenses gone: %v", err)
	}
}

func (d lensedDocument) requireRemovedBehindNoRow(t *testing.T, state string) {
	t.Helper()
	stands, err := graphcensus.ObjectRowStands(context.Background(), d.settle.database.Pool, graphstore.KindArtifact, d.document.RefKey)
	if err != nil {
		t.Fatalf("read whether a row stands at %s: %v", d.address, err)
	}
	if held := storedNodeOf(t, d.settle.database, d.address).State; held != state || stands {
		t.Fatalf("the node of %s reads %s and a row stands there: %t; the test's premise is its node %s behind no row", d.address, held, stands, state)
	}
	for _, node := range d.stood() {
		if held := storedNodeOf(t, d.settle.database, node).State; held != graphstore.StateLive {
			t.Fatalf("%s reads %s before the sweep, want live: the test's premise is that the removal took nothing beneath the document gone", node, held)
		}
	}
}

func TestTheOrphanSweepTakesEveryLensOnItsDocumentGone(t *testing.T) {
	t.Parallel()
	removed := newLensedDocument(t, "Notes a release before removes.md")
	settle := removed.settle
	x := uploadDocument(t, settle.handler, "/api/v1/issues/"+settle.issue.Key, "x-notes.md", "# X\n\nThe one paragraph of X.\n").Artifact
	xAddress := "dispatch://" + settle.issue.Key + "/artifact/" + x.Slug
	block := firstBlockOf(t, settle.handler, x.ID)
	blockNode, xb := x.RefKey+"#"+block, refs.BlockRef(xAddress, block)
	movePartOf(t, settle.database, settle.issue.Key, refs.BlockNodeKind, blockNode, graphstore.KindArtifact, removed.document.RefKey, false)
	lk := settle.invoke(t, "alice's trade-off analysis LK on X#b", settle.asAlice, map[string]any{"on": xb, "kind": "trade-off"})
	if got := recordedArtifactID(t, settle.database, lk); got != x.ID {
		t.Errorf("the lens %s on %s records the row %s, want %s, the row of %s, which the block's address names: a lens that records no row is never stale, so its staying live below would hold nothing",
			lk.Address, xb, got, x.ID, xAddress)
	}

	removeAsTheReleaseBefore(t, settle.database, removed.document)
	removed.requireRemovedBehindNoRow(t, graphstore.StateLive)
	removed.requireStaleBeforeTheSweep(t)
	ctx := context.Background()
	if err := graphcensus.StateOrphanedGone(ctx, settle.database, removed.document.RefKey); err != nil {
		t.Fatalf("sweep the orphaned node of %s: %v", removed.address, err)
	}
	for _, node := range []struct{ address, want string }{
		{removed.address, graphstore.StateGone}, {removed.lo.Address, graphstore.StateLive},
		{removed.fo.Address, graphstore.StateLive}, {removed.lp.Address, graphstore.StateLive},
	} {
		if state := storedNodeOf(t, settle.database, node.address).State; state != node.want {
			t.Errorf("after StateOrphanedGone of %s and before StateStaleLensesGone, %s reads %s, want %s: StateOrphanedGone states the document's node gone and nothing beneath it",
				removed.address, node.address, state, node.want)
		}
	}
	stateStaleLensesGoneAsTheTick(t, settle.database)
	for _, node := range append([]string{removed.address}, removed.stood()...) {
		if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateGone {
			t.Errorf("after the orphan sweep of %s, %s reads %s, want gone with the document it stood on", removed.address, node, state)
		}
	}
	requireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after the orphan sweep of %s, %s answers %s to %s, want 404", removed.address, read, status, login)
	}, removed.readers()...)
	place, err := graphstore.CurrentOut(ctx, settle.database.Pool, refs.BlockNodeKind, blockNode, []string{graphstore.TuplePartOf})
	if err != nil || len(place) != 1 || place[0].ToKind != graphstore.KindArtifact || place[0].ToID != removed.document.RefKey {
		t.Fatalf("X#b %s stands on %v (%v), want the node of %s alone: the test's premise is X#b moved under the removed document's node",
			xb, place, err, removed.address)
	}
	for _, node := range []string{xb, lk.Address} {
		if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateLive {
			t.Errorf("after the orphan sweep of %s, %s reads %s, want live: the block %s, moved under the removed document's node, and the lens %s on it belong to %s, whose row stands",
				removed.address, node, state, xb, lk.Address, xAddress)
		}
	}
}

func TestTheSweepTakesTheLensesOnADocumentAnotherBuildStatedGone(t *testing.T) {
	t.Parallel()
	removed := newLensedDocument(t, "Notes another build states gone.md")
	removeAsABuildStatingTheNodeGone(t, removed.settle.database, removed.document)
	removed.requireRemovedBehindNoRow(t, graphstore.StateGone)
	removed.requireStaleBeforeTheSweep(t)
	if owed := sweepAsTheTick(t, removed.settle.database); len(owed) != 0 {
		t.Errorf("the orphan sweep read %q as orphaned document nodes, want none: the node of %s reads gone, and the read answers no gone node",
			owed, removed.address)
	}
	for _, node := range removed.stood() {
		if state := storedNodeOf(t, removed.settle.database, node).State; state != graphstore.StateGone {
			t.Errorf("after the orphan sweep, %s reads %s, want gone: its document %s was stated gone with no row and no cascade", node, state, removed.address)
		}
	}
	requireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after the orphan sweep, %s answers %s to %s, want 404", read, status, login)
	}, removed.readers()...)
}

// An older build that removed a document and made another one under its name left the lenses of the first on the
// address of the second. The row that a lens recorded says which of the two it was written on.
func TestTheSweepTakesTheLensesOfADocumentWhoseAddressAnotherRowTook(t *testing.T) {
	t.Parallel()
	const name = "Notes made again.md"
	removed := newLensedDocument(t, name)
	settle := removed.settle
	removeAsTheReleaseBefore(t, settle.database, removed.document)
	second := emptyDocument(t, settle.handler, settle.issue.Key, name)
	if second.ID == removed.document.ID || second.RefKey != removed.document.RefKey {
		t.Fatalf("the second document is row %s at %s and the first was row %s at %s; the test's premise is two rows at one address",
			second.ID, second.RefKey, removed.document.ID, removed.document.RefKey)
	}
	kept := settle.invoke(t, "alice's trade-off analysis of the second document", settle.asAlice, map[string]any{"on": removed.address, "kind": "trade-off"})
	if got := recordedArtifactID(t, settle.database, kept); got != second.ID {
		t.Fatalf("the lens %s records the row %s, want %s, the row at %s when it was written", kept.Address, got, second.ID, removed.address)
	}
	for _, node := range removed.stood() {
		if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateLive {
			t.Fatalf("%s reads %s before the sweep, want live: the test's premise is a lens that outlived its document", node, state)
		}
	}
	sweepAsTheTick(t, settle.database)
	for _, node := range removed.stood() {
		if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateGone {
			t.Errorf("after the sweep, %s reads %s, want gone: it stood on the row %s, which is removed", node, state, removed.document.ID)
		}
	}
	for _, node := range []string{removed.address, kept.Address} {
		if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateLive {
			t.Errorf("after the sweep, %s reads %s, want live: it belongs to the row %s, which stands", node, state, second.ID)
		}
	}
	requireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after the sweep, %s answers %s to %s, want 404", read, status, login)
	}, removed.readers()...)
}
