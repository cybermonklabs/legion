//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func WriteBrowserMark(t testing.TB, database *store.Store, documentService *docs.Service, artifactID string, mark docs.MarkSpec, quote string) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin browser mark: %v", err)
	}
	defer tx.Rollback(context.Background())
	ctx, ledger := documentService.Join(context.Background(), tx)
	defer ledger.Discard()
	if _, err := documentService.MarkQuote(ctx, artifactID, mark, quote, nil); err != nil {
		t.Fatalf("write browser mark: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit browser mark: %v", err)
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
