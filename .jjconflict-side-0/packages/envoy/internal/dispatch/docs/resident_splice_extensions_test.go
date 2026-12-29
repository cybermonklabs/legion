package docs

import (
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestResidentBrowserSpliceExtensionsCountWholeRenders(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	shadow := watchRenders(t, service, artifactID)
	seedServiceText(t, service, artifactID, "Intro calls [^n].\n\n[^n]: The note text.\n\n| a | b |\n| - | - |\n| The cell text | other |\n\n- one\n\nBetween the lists.\n\n- two\n\nLast paragraph.\n")
	browser := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	measure := shadow.measure()
	text := browser.text("The note text")
	browser.send(func(txn *crdt.Transaction) { text.Insert(txn, len("The note text"), " edited", nil) })
	browser.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		for _, block := range tree.Children {
			if block.Type != "table" {
				continue
			}
			row := block.Children[1]
			attrs, ok := row.Children[0].Attrs.Core.(pmdoc.TableCellAttrs)
			if !ok {
				t.Fatal("table body cell holds no typed attributes")
			}
			attrs.Colspan = pmdoc.Some(2.0)
			row.Children[0].Attrs.Core = attrs
			row.Children = row.Children[:1]
			return tree
		}
		t.Fatal("seed holds no table")
		return nil
	})
	text = browser.text("The cell text")
	browser.send(func(txn *crdt.Transaction) { text.Insert(txn, len("The cell text"), " edited", nil) })
	browser.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		for _, block := range tree.Children {
			if block.Type == "paragraph" && pmdoc.TextContent(block) == "Between the lists." {
				block.Children = nil
				return tree
			}
		}
		t.Fatal("seed holds no paragraph between the lists")
		return nil
	})
	waitForLandedAppends(t, service, artifactID)
	shadow.check(t)
	got := measure.since()
	t.Logf("browser commits=%d whole=%d incremental=%d reused=%d untouched=%d", got.observed(), got.noteRendered, got.noteIncremental, got.noteReused, got.noteUntouched)
	measure.expect(t, renderPaths{noteIncremental: 4})
}
