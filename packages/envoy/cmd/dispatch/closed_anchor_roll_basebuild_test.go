//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go. This file's test reads
// the base release the Verification document's preamble builds once per head (baseRelease), and
// is run as
//
//	go test -tags basebuild -timeout 30m ./cmd/dispatch -run '^TestAClosedAnchorWhoseBlockTheBaseDeletedIsClearedAtTheNextRefresh$' -count=1 -v

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// rollSigningKey is the one DISPATCH_SIGNING_KEY both builds of this roll carry: a process whose
// key a live peer does not share refuses to start (processes.Register).
const rollSigningKey = "closed-anchor-roll-signing-key"

// rollHeadBuildStamp is the commit this head is stamped with for the test, which no base release
// carries, so the two processes serve two builds as a roll has them.
const rollHeadBuildStamp = "2260226022602260226022602260226022602260"

// A write the release before this one takes follows that release's rules, and this release's
// later refreshes take the marks and ids it left. This is that rule for the clear of a
// closed anchor's block id.
//
// A comment and an ask are anchored in one block through this head and each is closed, so each
// row names that block and neither is refreshed again by its own mark. The base release then
// deletes the block: its refresh reads no closed row at all, so each row keeps a block id no
// block of the document holds. This head then edits the document, and its refresh - which reads
// the closed rows - takes that id off each row and records the clear. A callout written
// afterwards under the deleted block's id is no block of either anchor: each read through this
// head answers no anchor_block.
//
// Its control is this head's refresh with the clear of closed rows removed, under which the last
// read names the callout.
func TestAClosedAnchorWhoseBlockTheBaseDeletedIsClearedAtTheNextRefresh(t *testing.T) {
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", rollHeadBuildStamp)

	previous := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: base, SigningKey: rollSigningKey})
	previous.waitHealthy(t)
	current := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: head, SigningKey: rollSigningKey})
	current.waitHealthy(t)

	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	defer func() { _ = database.Close(ctx) }()

	current.call(t, http.MethodPost, "/api/v1/projects", `{"key":"ROLL","name":"A roll"}`, http.StatusCreated)
	issue, artifact := createCensusIssue(t, current, "ROLL", "A closed anchor over a roll",
		"# Spec\n\nIntro.\n\nAlpha beta.\n\nOutro.\n")

	comment := rollAnchoredComment(t, current, issue, "beta")
	ask := rollAnchoredAsk(t, current, issue, "Alpha")
	if comment.block == "" || ask.block == "" {
		t.Fatalf("the creates pinned the blocks %q and %q, want each to name the block its mark lies in", comment.block, ask.block)
	}
	if comment.block != ask.block {
		t.Fatalf("the comment names the block %q and the ask %q, want both in the one block the base deletes", comment.block, ask.block)
	}
	held := comment.block
	current.call(t, http.MethodPost, "/api/v1/comments/"+comment.id+"/resolve", `{}`, http.StatusOK)
	current.call(t, http.MethodPost, "/api/v1/asks/"+ask.id+"/resolve",
		`{"kind":"resolved","reason":"Decided elsewhere."}`, http.StatusOK)

	// The base release deletes the anchored block. Its refresh reads no closed row, so each row
	// keeps the id of a block the document no longer holds.
	previous.call(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits",
		fmt.Sprintf(`{"ops":[{"op":"delete","block":%q}]}`, held), http.StatusOK)
	for _, row := range []struct{ table, id string }{{"comments", comment.id}, {"asks", ask.id}} {
		if block := rollAnchorBlockID(t, ctx, database, row.table, row.id); block != held {
			t.Fatalf("after the base release's delete the %s row names the block %q, want %q: the base release clears no closed anchor, which is what this row runs against",
				row.table, block, held)
		}
	}

	// This head edits the document, and its refresh takes the id off each closed row.
	current.call(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits",
		`{"ops":[{"op":"replace","find":"Intro.","with":"Intro, revised."}]}`, http.StatusOK)
	for _, row := range []struct{ table, id string }{{"comments", comment.id}, {"asks", ask.id}} {
		if block := rollAnchorBlockID(t, ctx, database, row.table, row.id); block != "" {
			t.Errorf("after this head's edit the %s row names the block %q, want none: the block it named is gone",
				row.table, block)
		}
		if cleared := rollClearedBlockID(t, ctx, database, row.table, row.id); cleared != held {
			t.Errorf("after this head's edit the %s row records cleared_block_id %q, want %q",
				row.table, cleared, held)
		}
	}

	// A callout written under the deleted block's id is no block of either anchor.
	current.call(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits",
		fmt.Sprintf(`{"ops":[{"op":"insert","markdown":%q,"after":"end"}]}`,
			":::callout{#"+held+" kind=\"note\" title=\"T\"}\nbeta\n:::"), http.StatusOK)
	if block := rollReadAnchorBlock(t, current, "/api/v1/comments/"+comment.id, "comment"); block != "" {
		t.Errorf("after the callout the comment's anchor_block names %q, want no block", block)
	}
	if block := rollReadAnchorBlock(t, current, "/api/v1/asks/"+ask.id, "ask"); block != "" {
		t.Errorf("after the callout the ask's anchor_block names %q, want no block", block)
	}
}

// rollAnchoredRow is one anchored row this test made: its id and the block its create pinned.
type rollAnchoredRow struct {
	id, block string
}

// rollAnchoredComment creates a comment anchored on quote of the issue's spec through server.
func rollAnchoredComment(t *testing.T, server *dispatchProcess, issue, quote string) rollAnchoredRow {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"body":   "On " + quote + ".",
		"anchor": map[string]any{"artifact": "spec", "quote": quote},
	})
	if err != nil {
		t.Fatalf("encode the comment on %q: %v", quote, err)
	}
	created := server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", string(body), http.StatusCreated)
	return rollAnchoredRowOf(t, created, "comment on "+quote)
}

// rollAnchoredAsk opens an ask anchored on quote of the issue's spec through server.
func rollAnchoredAsk(t *testing.T, server *dispatchProcess, issue, quote string) rollAnchoredRow {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"question": "Is " + quote + " right?",
		"anchor":   map[string]any{"artifact": "spec", "quote": quote},
	})
	if err != nil {
		t.Fatalf("encode the ask on %q: %v", quote, err)
	}
	created := server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", string(body), http.StatusCreated)
	return rollAnchoredRowOf(t, created, "ask on "+quote)
}

// rollAnchoredRowOf reads the id and the anchor's block id out of a create's answer.
func rollAnchoredRowOf(t *testing.T, created []byte, what string) rollAnchoredRow {
	t.Helper()
	var answer struct {
		ID     string `json:"id"`
		Anchor *struct {
			BlockID *string `json:"block_id"`
		} `json:"anchor"`
	}
	if err := json.Unmarshal(created, &answer); err != nil || answer.ID == "" {
		t.Fatalf("read the %s this head created: %v: %s", what, err, created)
	}
	if answer.Anchor == nil || answer.Anchor.BlockID == nil {
		t.Fatalf("the %s this head created pinned no block: %s", what, created)
	}
	return rollAnchoredRow{id: answer.ID, block: *answer.Anchor.BlockID}
}

// rollAnchorBlockID is the block id the row's stored anchor names, "" where it names none.
func rollAnchorBlockID(t *testing.T, ctx context.Context, database *pgx.Conn, table, id string) string {
	t.Helper()
	var block *string
	if err := database.QueryRow(ctx,
		`select nullif(anchor->>'block_id', '') from `+table+` where id = $1::uuid`, id).Scan(&block); err != nil {
		t.Fatalf("read the block id of the %s row %s: %v", table, id, err)
	}
	if block == nil {
		return ""
	}
	return *block
}

// rollClearedBlockID is the block id a clear took off the row, "" where none is recorded.
func rollClearedBlockID(t *testing.T, ctx context.Context, database *pgx.Conn, table, id string) string {
	t.Helper()
	var cleared *string
	if err := database.QueryRow(ctx,
		`select anchor->>'cleared_block_id' from `+table+` where id = $1::uuid`, id).Scan(&cleared); err != nil {
		t.Fatalf("read the cleared block id of the %s row %s: %v", table, id, err)
	}
	if cleared == nil {
		return ""
	}
	return *cleared
}

// rollReadAnchorBlock is the block the single-record read of the row places its anchor beside,
// "" where the read names none.
func rollReadAnchorBlock(t *testing.T, server *dispatchProcess, path, key string) string {
	t.Helper()
	read := server.call(t, http.MethodGet, path, "", http.StatusOK)
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(read, &answer); err != nil {
		t.Fatalf("read %s: %v: %s", path, err, read)
	}
	held, ok := answer[key]
	if !ok {
		t.Fatalf("the read of %s answers no %s: %s", path, key, read)
	}
	var record struct {
		AnchorBlock *struct {
			ID string `json:"id"`
		} `json:"anchor_block"`
		AnchorBlockError string `json:"anchor_block_error"`
	}
	if err := json.Unmarshal(held, &record); err != nil {
		t.Fatalf("read the %s of %s: %v: %s", key, path, err, read)
	}
	if record.AnchorBlockError != "" {
		t.Fatalf("the read of %s answers anchor_block_error %q, so it could not read the document", path, record.AnchorBlockError)
	}
	if record.AnchorBlock == nil {
		return ""
	}
	return record.AnchorBlock.ID
}
