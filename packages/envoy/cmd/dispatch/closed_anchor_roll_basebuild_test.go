//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const rollSigningKey = "closed-anchor-roll-signing-key"

const rollHeadBuildStamp = "2260226022602260226022602260226022602260"

//nolint:paralleltest // the second unreserved Dispatch process calls requireRunsAlone, which changes the environment with t.Setenv.
func TestAClosedAnchorWhoseBlockTheBaseDeletedIsClearedAtTheNextRefresh(t *testing.T) {
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", rollHeadBuildStamp, serverTag)

	previous := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: base, EarlierBuild: true, SigningKey: rollSigningKey})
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

	previous.call(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits",
		fmt.Sprintf(`{"ops":[{"op":"delete","block":%q}]}`, held), http.StatusOK)
	for _, row := range []struct{ table, id string }{{"comments", comment.id}, {"asks", ask.id}} {
		if block := rollAnchorBlockID(t, ctx, database, row.table, row.id); block != held {
			t.Fatalf("after the base release's delete the %s row names the block %q, want %q: the base release clears no closed anchor, which is what this row runs against",
				row.table, block, held)
		}
	}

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

type rollAnchoredRow struct {
	id, block string
}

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
