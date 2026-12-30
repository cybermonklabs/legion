//go:build testhooks

package apitest

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func WaitForLiveText(t *testing.T, documentService *docs.Service, artifactID, want string) {
	t.Helper()
	testwait.Until(t, "the live document to show "+strconv.Quote(want)+" (the text last read)", func() (string, bool) {
		text, err := documentService.Text(context.Background(), artifactID)
		if err != nil {
			t.Fatalf("read live document: %v", err)
		}
		return text, strings.Contains(text, want)
	})
}

func RenderDocument(t *testing.T, document *crdt.Doc) string {
	t.Helper()
	tree, err := pmdoc.Read(document.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read document tree: %v", err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render document tree: %v", err)
	}
	return markdown
}

func CloseTestGate(gate chan struct{}) {
	if gate == nil {
		return
	}
	select {
	case <-gate:
		return
	default:
		close(gate)
	}
}

func InsertLiveBlocks(database *store.Store, documentService docs.API, artifactID, markdown string, actor model.Actor) error {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documentService.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := documentService.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, actor, nil); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}
