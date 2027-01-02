//go:build !race

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
)

//nolint:paralleltest // it holds a history of over a million items.
func TestARebuildPastTheCapStartsFromTheSavedVersionWhereDispatchCannotReadTheDocument(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	letTheColdFoldFinish(t)
	seedServiceText(t, service, artifactID, pastCapFirst)
	settleCurrentGeneration(t, service, artifactID)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	storeHistoryPastTheCap(t, service, artifactID, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		fragment.InsertElement(txn, 0, crdt.NewYXmlElement("list_item"))
		return nil
	})
	saved := savedVersionsOf(t, service, artifactID)

	report, written, err := rebuildDocument(t, service, artifactID, nil)
	if err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	requireSource(t, report, FromSavedVersion, len(saved))
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != pastCapFirst || written.Wrote {
		t.Fatalf("the rebuilt document reads %q (%v), want its saved version %q and no new one", text, err, pastCapFirst)
	}
}
