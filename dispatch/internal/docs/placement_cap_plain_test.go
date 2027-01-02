//go:build !race && testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// A refused insert on a document whose stored history decodes, but whose retry at the anchor the
// refusal names would carry the live state past the decode cap, names that anchor: the retry is an
// edit, which rebuilds the history (rebuildUpload), so the cap is no cause to withhold it. The
// advice reserves no room: with a room of the document open here, the identical batch at that
// anchor is refused as the edit's rebuild is, and changes nothing. With every room closed it is
// taken: the stored history is one update of the document the retry left, every client of the
// history it replaced is retired, every saved version stays, and a cold load of the store reads
// the inserted text. An unconditional batch is qualified after its apply refused it; a conditional
// batch that deletes a table row is qualified by its table check, before the write reads the
// document (prevalidateLiveOperations).
//
//nolint:paralleltest // its document holds about a million CRDT items.
func TestAnInsertRefusedPastTheDecodeCapNamesItsRetryAnchor(t *testing.T) {
	insertRefusedPastTheDecodeCap(t, false)
}

//nolint:paralleltest // its document holds about a million CRDT items.
func TestAConditionalInsertRefusedPastTheDecodeCapNamesItsRetryAnchor(t *testing.T) {
	insertRefusedPastTheDecodeCap(t, true)
}

func insertRefusedPastTheDecodeCap(t *testing.T, conditional bool) {
	const margin = 32
	ctx := context.Background()
	database := storetest.Open(t)
	markdown := ":::requirement{#r1}\nRule.\n:::\n"
	if conditional {
		markdown = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n" + markdown
	}
	document, replaced, prior := documentNearTheDecodeCap(t, database, markdown, margin)

	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	history := historyCountOf(t, service, document)
	saved := savedVersionsOf(t, service, document)
	storedRows := func() string {
		t.Helper()
		var rows string
		if err := database.Pool.QueryRow(ctx, `
			select concat_ws(', ',
				(select 'updates ' || string_agg(version || ':' || md5(update), ' ' order by version) from doc_updates where artifact_id = $1),
				(select 'guarded ranges ' || string_agg(g::text, ' ' order by g::text) from doc_guarded_ranges g where artifact_id = $1),
				(select 'checkpoint ' || ceiling || ':' || coalesce(md5(state), 'no state') from doc_checkpoints where artifact_id = $1))
		`, document).Scan(&rows); err != nil {
			t.Fatalf("read the stored history's rows: %v", err)
		}
		return rows
	}
	before := storedRows()
	unchanged := func(what string) {
		t.Helper()
		if now := storedRows(); now != before {
			t.Fatalf("%s left the stored history %s, want it as it was, %s", what, now, before)
		}
	}

	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	var ops []model.EditOp
	var precondition *model.EditPrecondition
	if conditional {
		precondition = liveDocumentToken(t, service, document)
		ops = append(ops, model.EditOp{Op: "delete_row", Block: prior.Children[0].ID(), Index: json.RawMessage("1")})
	}
	index := len(ops)
	ops = append(ops, model.EditOp{Op: "insert", After: "Rule.", Markdown: "## H\n\n" + strings.Repeat("More.\n\n", margin)})
	_, err := joinedApplyOps(service, document, ops, actor, precondition)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation "+strconv.Itoa(index)+":") {
		t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation %d", err, err, index)
	}
	unchanged("the refused insert")
	offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
	if placement.OutsideRefused != nil || len(offered) != 1 || offered[0][1] != "after" || offered[0][2] != "r1" {
		t.Fatalf("the refusal offers %v with the cause %v, want the requirement's own anchor (after: \"block:r1\"): %v", offered, placement.OutsideRefused, err)
	}
	retry := slices.Clone(ops)
	retry[index].After = "block:r1"

	liveTree(t, service, document)
	_, err = joinedApplyOps(service, document, retry, actor, precondition)
	rebuildRefused(t, service, document, "the named retry beside a room open here", err, roomOpenHere, closeThenEdit, history)
	unchanged("the retry refused for the open room")
	if err := service.Evict(ctx, document); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}

	outcome, err := joinedApplyOps(service, document, retry, actor, precondition)
	if err != nil || !outcome.Changed || outcome.Applied != len(retry) {
		t.Fatalf("the named retry with no room open: changed %t, applied %d, error %v; want all %d operations applied", outcome.Changed, outcome.Applied, err, len(retry))
	}
	requireRebuiltEditHistory(t, service, document, history, replaced, saved)

	loaded := loadDocument(t, NewPgVersioned(database), document)
	if count := loaded.Doc.StructCount(); count*16 > maxUpdateItems {
		t.Fatalf("the rebuilt history holds %d items, want under a 16th of the cap of %d", count, maxUpdateItems)
	}
	tree, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatalf("read the rebuilt tree: %v", err)
	}
	text, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, ":::\n\n## H\n\nMore.\n\n") || strings.Count(text, "More.") != margin {
		t.Fatalf("the rebuilt document reads %q, want the heading and its %d paragraphs after the requirement", text, margin)
	}
	if conditional && (strings.Contains(text, "| delete ") || !strings.Contains(text, "| retain ")) {
		t.Fatalf("the rebuilt document reads %q, want the table's delete row gone and its retain row kept", text)
	}
}

// TestAnEditThatKeepsTheTextOwesASettlementWhereItRebuildsTheHistory: the batch writes a paragraph
// again in its own place, which changes its block id alone, and the history has no room for that.
//
//nolint:paralleltest // its document holds about a million CRDT items.
func TestAnEditThatKeepsTheTextOwesASettlementWhereItRebuildsTheHistory(t *testing.T) {
	database := storetest.Open(t)
	document, replaced, before := documentNearTheDecodeCap(t, database, "Kept paragraph.\n\nRewritten paragraph.\n", 0)
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	history := historyCountOf(t, service, document)
	saved := savedVersionsOf(t, service, document)
	settle(t, database, document)

	outcome, err := joinedApplyOps(service, document, []model.EditOp{
		{Op: "delete", Block: before.Children[1].ID()},
		{Op: "insert", After: "Kept paragraph.", Markdown: "Rewritten paragraph."},
	}, model.Actor{Kind: "user", ID: "alice"}, nil)
	if err != nil || outcome.Changed || outcome.Applied != 2 {
		t.Fatalf("the edit: changed %t, applied %d, error %v; want both operations applied and the text unchanged", outcome.Changed, outcome.Applied, err)
	}
	requireRebuiltEditHistory(t, service, document, history, replaced, saved)
	after, err := treeOf(loadDocument(t, NewPgVersioned(database), document).Doc)
	if err != nil {
		t.Fatalf("read the rebuilt tree: %v", err)
	}
	was, wasErr := pmdoc.Render(before)
	now, nowErr := pmdoc.Render(after)
	if wasErr != nil || nowErr != nil || now != was || after.Children[1].ID() == before.Children[1].ID() {
		t.Fatalf("the edit left %q (%v) with the block %q, want the text %q (%v) under a new id", now, nowErr, after.Children[1].ID(), was, wasErr)
	}
	if owed, err := settlementPending(t.Context(), database.Pool, document); err != nil || !owed {
		t.Errorf("after the edit the document owes a settlement: %t (%v), want one: no other process would settle its new block id", owed, err)
	}
}

func documentNearTheDecodeCap(t *testing.T, database *store.Store, markdown string, margin int) (document string, clients []crdt.ClientID, tree *pmdoc.Node) {
	t.Helper()
	ctx := context.Background()
	document = createDocument(t, database, markdown)
	seeder := New(testServiceDeps(database))
	seeder.SetFormGate(formKept)
	seedServiceText(t, seeder, document, markdown)
	drainToGiveUp(t, seeder)
	if err := seeder.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	versioned := NewPgVersioned(database)
	fill := maxUpdateItems - margin - loadDocument(t, versioned, document).Doc.StructCount()
	if err := AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
		FillItemsForTest(transaction, "stored", fill)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if folded, err := versioned.Compact(ctx, document, 1); err != nil || folded == 0 {
		t.Fatalf("fold the stored history into one update: %d updates folded, error %v", folded, err)
	}
	loaded := loadDocument(t, versioned, document)
	if count := loaded.Doc.StructCount(); count != maxUpdateItems-margin {
		t.Fatalf("the stored document holds %d items, want %d", count, maxUpdateItems-margin)
	}
	if err := refuseUndecodable(loaded.Doc); err != nil {
		t.Fatalf("the fixture is past the cap before any write: %v", err)
	}
	tree, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatal(err)
	}
	return document, slices.Collect(maps.Keys(loaded.Doc.StateVector())), tree
}
