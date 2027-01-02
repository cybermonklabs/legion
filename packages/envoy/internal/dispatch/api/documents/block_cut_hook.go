//go:build testhooks

package documents

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type blockCutInput struct {
	BlockID  string  `json:"block_id" required:"true"`
	Excerpt  *string `json:"excerpt" required:"true"`
	Text     *string `json:"text,omitempty"`
	TextGone bool    `json:"text_gone,omitempty"`
}

type blockCutAnswer struct {
	BlockID    string `json:"block_id"`
	TextSHA256 string `json:"text_sha256"`
}

var errNoIndexedBlock = errors.New("the document's latest indexed version holds no such block")

var errNoRecordedText = errors.New("no text of the block is recorded for the body's text to replace")

func (s *Server) seedBlockCut(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	var input blockCutInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.BlockID == "" || input.Excerpt == nil || input.Text != nil && input.TextGone {
		core.WriteError(w, r, apicode.InvalidBody,
			"want {block_id: a block of the document, excerpt: the cut a reference read shows for it, text: the block's text the cut was made from, or absent, text_gone: true to delete every text recorded of the block, never beside text}")
		return
	}
	answer := blockCutAnswer{BlockID: input.BlockID}
	err = s.writeBlockCut(r.Context(), artifact.ID, input, func(tx pgx.Tx, sum string) error {
		answer.TextSHA256 = sum
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: answer})
	})
	switch {
	case errors.Is(err, errNoIndexedBlock):
		core.WriteError(w, r, apicode.BlockNotFound, fmt.Sprintf("block %q: %v", input.BlockID, err))
	case errors.Is(err, errNoRecordedText):
		core.WriteError(w, r, apicode.InvalidBody, fmt.Sprintf("block %q: %v", input.BlockID, err))
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		routing.WriteJSON(w, http.StatusOK, answer)
	}
}

func (s *Server) writeBlockCut(ctx context.Context, artifactID string, input blockCutInput, last func(tx pgx.Tx, sum string) error) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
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
		return errNoIndexedBlock
	}
	if err != nil {
		return fmt.Errorf("write the block's cut: %w", err)
	}
	if input.Text != nil {
		replaced, err := tx.Exec(ctx, `
			update document_block_text_store t set kept_text = $3
			where t.artifact_id = $1 and t.block_id = $2
			  and t.version = (select max(held.version) from document_block_text_store held where held.artifact_id = $1 and held.block_id = $2)`,
			artifactID, input.BlockID, *input.Text)
		if err != nil {
			return fmt.Errorf("write the block's text: %w", err)
		}
		if replaced.RowsAffected() == 0 {
			return errNoRecordedText
		}
	}
	if input.TextGone {
		if _, err := tx.Exec(ctx, `delete from document_block_text_store where artifact_id = $1 and block_id = $2`, artifactID, input.BlockID); err != nil {
			return fmt.Errorf("delete the block's texts: %w", err)
		}
	}
	if err := last(tx, sum); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the block cut: %w", err)
	}
	return nil
}
