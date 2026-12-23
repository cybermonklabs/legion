//go:build testhooks

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// blockCutInput is the body of POST /api/v1/artifacts/{id}/_test/block-cut and of POST
// /api/v2/_test/artifacts/{id}/block-cut.
type blockCutInput struct {
	// BlockID is a block of the document's latest indexed version: a row of document_blocks.
	BlockID string `json:"block_id" required:"true"`
	// Excerpt is the cut a reference read shows for the block, byte for byte.
	Excerpt *string `json:"excerpt" required:"true"`
	// Text, where given, is the block's text the cut was made from: it replaces the text the
	// block's latest recorded version holds, and its SHA-256 becomes the block's text_sha256. It is
	// refused where no text of the block is recorded, as after text_gone.
	Text *string `json:"text,omitempty"`
	// TextGone deletes every text recorded of the block, so the text the cut was made from is gone.
	// It is refused beside Text.
	TextGone bool `json:"text_gone,omitempty"`
}

// blockCutAnswer is what the block-cut hook answers: the block and the text_sha256 its row holds.
type blockCutAnswer struct {
	BlockID    string `json:"block_id"`
	TextSHA256 string `json:"text_sha256"`
}

// errNoIndexedBlock is a block_id the document's latest indexed version holds no row of.
var errNoIndexedBlock = errors.New("the document's latest indexed version holds no such block")

// errNoRecordedText is a text for a block of which no text is recorded, so none for it to replace.
var errNoRecordedText = errors.New("no text of the block is recorded for the body's text to replace")

// seedBlockCut is POST /api/v1/artifacts/{id}/_test/block-cut and POST
// /api/v2/_test/artifacts/{id}/block-cut: it sets, with no event and no version, the excerpt
// document_blocks holds for one block of the document to the body's excerpt byte for byte, the cut
// a reference read shows for the block, and answers 200 {block_id, text_sha256}. With text it also
// writes text as the block's latest recorded text and its SHA-256 (refs.BlockTextSum) as the
// block's text_sha256, so the cut stands beside the text it was made from; with text_gone it
// deletes every text recorded of the block, so that text is gone. Either way it is a fixture
// writer: a cut that is no prefix of the block's text, and a block with no text, are states no
// writer of the index stores, which the reference graph's read of a task-form comment must answer
// all the same (graphExcerptsHidden). The document is read before the body, so an id that names
// none is answered 404 as on every route of a document, and a block_id its index holds no row of is
// 404 (apicode.BlockNotFound). A body with no block_id or no excerpt, or with text beside text_gone,
// is 400 INVALID_BODY, and so is a text for a block of which no text is recorded, as after
// text_gone; none of them stores anything. Test-only: mounted only under Deps.TestHooks.Enabled.
func (s *server) seedBlockCut(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	var input blockCutInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.BlockID == "" || input.Excerpt == nil || input.Text != nil && input.TextGone {
		writeError(w, r, apicode.InvalidBody,
			"want {block_id: a block of the document, excerpt: the cut a reference read shows for it, text: the block's text the cut was made from, or absent, text_gone: true to delete every text recorded of the block, never beside text}")
		return
	}
	sum, err := s.writeBlockCut(r.Context(), artifact.ID, input)
	switch {
	case errors.Is(err, errNoIndexedBlock):
		writeError(w, r, apicode.BlockNotFound, fmt.Sprintf("block %q: %v", input.BlockID, err))
	case errors.Is(err, errNoRecordedText):
		writeError(w, r, apicode.InvalidBody, fmt.Sprintf("block %q: %v", input.BlockID, err))
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		WriteJSON(w, http.StatusOK, blockCutAnswer{BlockID: input.BlockID, TextSHA256: sum})
	}
}

// writeBlockCut writes input's cut, and its text or the loss of it, for the block of artifactID it
// names, in one transaction, and answers the text_sha256 the block's row then holds. A text that
// replaces no recorded text rolls the cut and its sum back (errNoRecordedText).
func (s *server) writeBlockCut(ctx context.Context, artifactID string, input blockCutInput) (string, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var sum string
	if input.Text != nil {
		sum = refs.BlockTextSum(*input.Text)
	}
	err = tx.QueryRow(ctx, `
		update document_blocks set excerpt = $3, text_sha256 = coalesce(nullif($4, ''), text_sha256)
		where artifact_id = $1 and block_id = $2
		returning text_sha256`, artifactID, input.BlockID, *input.Excerpt, sum).Scan(&sum)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNoIndexedBlock
	}
	if err != nil {
		return "", fmt.Errorf("write the block's cut: %w", err)
	}
	if input.Text != nil {
		replaced, err := tx.Exec(ctx, `
			update document_block_texts t set text = $3
			where t.artifact_id = $1 and t.block_id = $2
			  and t.version = (select max(held.version) from document_block_texts held where held.artifact_id = $1 and held.block_id = $2)`,
			artifactID, input.BlockID, *input.Text)
		if err != nil {
			return "", fmt.Errorf("write the block's text: %w", err)
		}
		if replaced.RowsAffected() == 0 {
			return "", errNoRecordedText
		}
	}
	if input.TextGone {
		if _, err := tx.Exec(ctx, `delete from document_block_texts where artifact_id = $1 and block_id = $2`, artifactID, input.BlockID); err != nil {
			return "", fmt.Errorf("delete the block's texts: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit the block cut: %w", err)
	}
	return sum, nil
}
