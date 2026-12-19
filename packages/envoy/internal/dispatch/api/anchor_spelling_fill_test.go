package api

import (
	"context"
	"strings"
	"testing"
)

// Every read of a document's anchors finds its rows by comparing the anchor's artifact_id with
// the document's id as text, so a row that names that very document in a spelling only a release
// before migration 0148_asks_anchor_artifact_id wrote - upper case, braces, no hyphens - is
// outside all of them: the refresh never gives its mark a block and never takes one off it.
//
// Once the one rewrite of those spellings has reached the row, every one of those reads is the
// placement the ask reader gives it, and the row follows the anchor rules like any other: the
// block the delete took away is taken off it, with the clear's record, and the callout written
// afterwards under that id is no block of its own.
//
// Both rows run through the server's own reads. Their control is the rewrite that rewrites
// nothing: under it the open comment keeps the deleted block's id and the closed ask's
// anchor_block names the callout.
func TestAnAnchorAfterTheSpellingFillStaysOnItsText(t *testing.T) {
	t.Parallel()
	const seed = "Intro.\n\nAlpha beta.\n\nOutro.\n"

	t.Run("an open comment", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seed)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		storeLegacyAnchorSpelling(t, rig, "comments", comment.ID)
		runAnchorSpellingFill(t, rig)
		requireCanonicalAnchorSpelling(t, rig, "after the fill", "comments", comment.ID)

		rig.edit(t, "delete the anchored block", map[string]any{"op": "delete", "block": held})
		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "after the anchored block was deleted", comment.ID, stood)
		rig.requireCleared(t, "after the anchored block was deleted", "comments", comment.ID, held)

		rig.edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "beta"), "after": "end"})
		rig.requireComment(t, "after a callout was written under the deleted block's id", comment.ID, stood)
	})

	t.Run("a closed ask", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seed)
		ask := rig.ask(t, "Is beta right?", "beta")
		held := *ask.Anchor.BlockID
		rig.post(t, "resolve the ask", "/api/v1/asks/"+ask.ID+"/resolve",
			map[string]any{"kind": "resolved", "reason": "Decided elsewhere."})
		storeLegacyAnchorSpelling(t, rig, "asks", ask.ID)
		runAnchorSpellingFill(t, rig)
		requireCanonicalAnchorSpelling(t, rig, "after the fill", "asks", ask.ID)

		rig.edit(t, "delete the resolved ask's block", map[string]any{"op": "delete", "block": held})
		rig.requireAsk(t, "after the resolved ask's block was deleted", ask.ID, placement{quote: "beta"})
		rig.requireCleared(t, "after the resolved ask's block was deleted", "asks", ask.ID, held)

		rig.edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "beta"), "after": "end"})
		rig.requireAsk(t, "after a callout was written under the resolved ask's block id", ask.ID,
			placement{quote: "beta"})
	})
}

// storeLegacyAnchorSpelling rewrites the row's anchor to name its document in upper case, the
// spelling a release before migration 0148_asks_anchor_artifact_id could leave stored. It is
// written by SQL because no route of this build writes one.
func storeLegacyAnchorSpelling(t *testing.T, rig *anchorRig, table, id string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update `+table+` set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1
	`, id, strings.ToUpper(rig.spec)); err != nil {
		t.Fatalf("store the %s row's document in a legacy spelling: %v", table, err)
	}
}

// runAnchorSpellingFill makes the one pass that rewrites those spellings, as the boot makes it
// under its lease (api.RunAnchorArtifactSpellingFill).
func runAnchorSpellingFill(t *testing.T, rig *anchorRig) {
	t.Helper()
	if _, err := rig.documents.FillAnchorArtifactSpellings(context.Background()); err != nil {
		t.Fatalf("run the anchor artifact spelling fill: %v", err)
	}
}

// requireCanonicalAnchorSpelling fails t unless the row's anchor names its document in the
// spelling every reader of a document's anchors compares.
func requireCanonicalAnchorSpelling(t *testing.T, rig *anchorRig, when, table, id string) {
	t.Helper()
	var held string
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select anchor->>'artifact_id' from `+table+` where id = $1`, id).Scan(&held); err != nil {
		t.Fatalf("read the artifact_id of the %s row %s: %v", table, id, err)
	}
	if held != rig.spec {
		t.Fatalf("%s: the %s row names the document %q, want the canonical %q", when, table, held, rig.spec)
	}
}
