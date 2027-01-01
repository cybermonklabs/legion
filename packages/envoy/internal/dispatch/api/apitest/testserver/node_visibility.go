//go:build testhooks

package testserver

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refsindex"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func PersonNodeOn(page graph.PersonNodesForTest, id string) bool {
	return slices.ContainsFunc(page.Rows, func(row graph.PersonNodeForTest) bool { return row.ID == id })
}

func SeedPrivateNode(t *testing.T, private bool) apitest.PrivateNodeFixture {
	t.Helper()
	ctx := context.Background()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{apitest.PrivateNodePhrase: apitest.QueryVector()}}
	database := storetest.Open(t)
	rig := NewBrokerTokenRigOn(t, TestServerOptions{Store: database, Embedder: embedder})
	handler := rig.Handler
	issue := apitest.CreateInteractionIssue(t, handler, "PRIV", "A private node in public company",
		"# Spec\n\nA passage about "+apitest.PrivateNodePhrase+".")
	fixture := apitest.PrivateNodeFixture{Handler: handler, Database: database, Issue: issue.Key,
		SpecID: issue.PrimaryArtifactID, Broker: rig.Broker}
	if err := database.Pool.QueryRow(ctx,
		`select ref_key from artifacts where id = $1::uuid`, fixture.SpecID).Scan(&fixture.RefKey); err != nil {
		t.Fatalf("read the spec's address: %v", err)
	}
	fixture.PublicComment = apitest.CreateThreadComment(t, handler, fixture.Issue,
		map[string]any{"body": "A remark its author wrote for everyone."}, "alice").ID
	node := func(blockID string) string { return fixture.RefKey + "#" + blockID }
	fixture.First, fixture.Private, fixture.Last = node("first"), node(apitest.PrivateBlockID), node("last")
	blocks := []struct{ id, excerpt string }{{"first", "The first passage."}, {"last", "The last passage."}}
	if private {
		blocks = []struct{ id, excerpt string }{blocks[0], {apitest.PrivateBlockID, "A passage about " + apitest.PrivateNodePhrase + "."}, blocks[1]}
	}
	var markdown strings.Builder
	var windowed []pmdoc.BlockOffset
	for _, block := range blocks {
		apitest.SeedExec(t, database, "a block of the spec", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, 'paragraph', '', $4, 1, now())
		`, fixture.SpecID, block.id, node(block.id), block.excerpt)
		if markdown.Len() > 0 {
			markdown.WriteString("\n\n")
		}
		windowed = append(windowed, pmdoc.BlockOffset{
			ID: block.id, Type: "paragraph", From: markdown.Len(), To: markdown.Len() + len(block.excerpt),
		})
		markdown.WriteString(block.excerpt)
	}
	windows, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document's windows: %v", err)
	}
	defer windows.Rollback(ctx)
	if err := refsindex.WriteDocumentWindows(ctx, windows, fixture.SpecID, markdown.String()+"\n", windowed); err != nil {
		t.Fatalf("write the document's windows: %v", err)
	}
	if err := windows.Commit(ctx); err != nil {
		t.Fatalf("commit the document's windows: %v", err)
	}
	apitest.EmbedWindowsAs(t, database, embedder, "document_block", fixture.SpecID, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, database, embedder)
	if !private {
		return fixture
	}
	apitest.SeedExec(t, database, "the private block's text at version 1", `
		insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, $2, 1, $3)
	`, fixture.SpecID, apitest.PrivateBlockID, "A passage about "+apitest.PrivateNodePhrase+".")
	for _, link := range []struct{ from, fromNode, to string }{
		{"first", fixture.First, fixture.Private},
		{apitest.PrivateBlockID, fixture.Private, fixture.Last},
	} {
		apitest.SeedExec(t, database, "a link of the chain", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ($1::uuid, $2, $3, 'block', $4, 'mentions', 1)
		`, fixture.SpecID, link.from, link.fromNode, link.to)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, replies_to_block)
		values ($1, '{"kind":"user","id":"bob"}', 'A public answer.', $2)
		returning id::text
	`, fixture.Issue, fixture.Private).Scan(&fixture.Comment); err != nil {
		t.Fatalf("seed the public comment: %v", err)
	}
	apitest.SeedExec(t, database, "the comment's citation of the private block", `
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('comment', $1, 'mentions', 'block', $2)
	`, fixture.Comment, fixture.Private)
	author := apitest.PrivateNodeAuthor()
	var drawn string
	if err := database.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&drawn); err != nil {
		t.Fatalf("draw the private comment's id: %v", err)
	}
	fixture.PrivateComment = fixture.SharedCommentPrefix() + drawn[apitest.SharedCommentLength:]
	at := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the private nodes' write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: "block", ID: fixture.Private, Supertag: "block", State: graphstore.StateLive,
		MadeAt: at, MadeBy: author, SourceEvent: graphstore.NoEvent,
	}, graphstore.Node{
		Kind: graphstore.KindComment, ID: fixture.PrivateComment, Supertag: graphstore.KindComment, State: graphstore.StateLive,
		MadeAt: at, MadeBy: author, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("write the private nodes: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into comments (id, issue_key, author, body, node_kind, node_address, created_at)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}', $3, $4, $1, $5)
	`, fixture.PrivateComment, fixture.Issue, "A private remark about "+apitest.PrivateNodePhrase+".", graphstore.KindComment, at); err != nil {
		t.Fatalf("write the private comment's row: %v", err)
	}
	for _, written := range []struct{ kind, id string }{{"block", fixture.Private}, {graphstore.KindComment, fixture.PrivateComment}} {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return graphstore.QueueAuthored(b, written.kind, written.id, author, at, graphstore.NoEvent)
		}); err != nil {
			t.Fatalf("record who wrote the private %s: %v", written.kind, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the private nodes' write: %v", err)
	}
	return fixture
}
