//go:build testhooks

package apitest

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
