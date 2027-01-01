//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func WriteBrowserMark(t testing.TB, database *store.Store, documentService *docs.Service, artifactID string, mark docs.MarkSpec, quote string) {
	t.Helper()
	WriteLiveDocument(t, database, documentService, func(ctx context.Context) error {
		_, err := documentService.MarkQuote(ctx, artifactID, mark, quote, nil)
		return err
	})
}

func WriteLiveDocument(t testing.TB, database *store.Store, documents docs.API, write func(ctx context.Context) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document's write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined); err != nil {
		t.Fatalf("write to the document: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the document's write: %v", err)
	}
}

func BrowserSuggestionAttrs(id, by, kind string) *pmdoc.MarkAttrs {
	return &pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
		ID: pmdoc.Some(id), By: pmdoc.Some(by), Kind: pmdoc.Some(kind),
	}}
}

const MalformedAsk = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n\n```\ncode\n```\n:::\n"

func WriteBrowserDocument(t *testing.T, documentService *docs.Service, artifactID, markdown string) {
	t.Helper()
	written, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the browser's document: %v", err)
	}
	peer := ConnectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = written.Children
		return nil
	})
	rendered, err := pmdoc.Render(written)
	if err != nil {
		t.Fatalf("render the browser's document: %v", err)
	}
	WaitForLiveText(t, documentService, artifactID, rendered)
}

const AskSpec = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\nAfter.\n"
