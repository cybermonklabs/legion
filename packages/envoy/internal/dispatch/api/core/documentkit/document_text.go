package documentkit

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type ArtifactText struct {
	Asks         []displaymodel.TextAskWithTrees `json:"asks,omitzero"`
	DeleteCount  *int64                          `json:"delete_count,omitempty"`
	Markdown     string                          `json:"markdown"`
	MarkdownTree displaymodel.DisplayTree        `json:"markdown_tree,omitempty"`
	Token        string                          `json:"token"`
	Unsettled    bool                            `json:"unsettled"`
	Version      *int                            `json:"version"`
	Blocks       *[]model.ArtifactBlock          `json:"blocks,omitempty"`
}

func ShapeTextAsks(reader *texttrees.Reader, asks []displaymodel.TextAskWithTrees) {
	if reader == nil {
		return
	}
	for index := range asks {
		entry := &asks[index]
		reader.TextOf(&entry.AnswerTree, entry.Answer)
		if entry.Selected != nil {
			texttrees.RegisterSelectedLabels(reader, *entry.Selected, &entry.SelectedTrees)
		}
	}
}

func ReadsAsks(r *http.Request) bool {
	return r.Header.Get(contracts.DispatchAsksHeader) == "1"
}

func (s *Server) DocumentText(ctx context.Context, artifactID, place string, withBlocks, kept bool) (ArtifactText, error) {
	var text docs.AskedText
	var blocks *[]model.ArtifactBlock
	if _, atCut := asof.CutFrom(ctx); atCut {
		var err error
		if text, blocks, err = s.artifactTextAtTheCut(ctx, artifactID, place, withBlocks, kept); err != nil {
			return ArtifactText{}, err
		}
	} else {
		read := s.Deps.Docs.TextWithAsks
		// kept for one release: stored-ask-state
		if kept {
			read = s.Deps.Docs.KeptText
		}
		var err error
		if text, err = read(ctx, artifactID, withBlocks); err != nil {
			return ArtifactText{}, err
		}
		if withBlocks {
			if err := s.describeBlocks(ctx, artifactID, text.Blocks); err != nil {
				return ArtifactText{}, err
			}
			blocks = textBlocks(text.Blocks)
		}
	}
	// kept for one release: stored-ask-state
	version, unsettled, err := s.versionOfText(ctx, artifactID, text.Kept)
	if err != nil {
		return ArtifactText{}, err
	}
	return answeredText(text, blocks, version, unsettled), nil
}

func textBlocks(blocks []model.ArtifactBlock) *[]model.ArtifactBlock {
	if blocks == nil {
		blocks = []model.ArtifactBlock{}
	}
	return &blocks
}

func answeredText(text docs.AskedText, blocks *[]model.ArtifactBlock, version *int, unsettled bool) ArtifactText {
	return ArtifactText{
		Asks: displaymodel.TextAsksWithTrees(text.Asks), Markdown: text.Markdown, Token: text.Token, Unsettled: unsettled, Version: version,
		Blocks: blocks,
	}
}

func (s *Server) documentTexts(ctx context.Context, artifactIDs, places []string, withBlocks, kept bool) ([]ArtifactText, error) {
	if _, atCut := asof.CutFrom(ctx); atCut || len(artifactIDs) == 1 {
		texts := make([]ArtifactText, len(artifactIDs))
		for index, artifactID := range artifactIDs {
			text, err := s.DocumentText(ctx, artifactID, places[index], withBlocks, kept)
			if err != nil {
				return nil, core.UnreadDocument(artifactID, err)
			}
			texts[index] = text
		}
		return texts, nil
	}
	read := s.Deps.Docs.TextsWithAsks
	// kept for one release: stored-ask-state
	if kept {
		read = s.Deps.Docs.KeptTexts
	}
	asked, askErr := read(ctx, artifactIDs, withBlocks)
	texts, err := s.describedTexts(ctx, artifactIDs[:len(asked)], asked, withBlocks)
	if err != nil {
		return nil, err
	}
	if askErr != nil {
		return nil, core.UnreadDocument(artifactIDs[len(asked)], askErr)
	}
	return texts, nil
}

func (s *Server) describedTexts(ctx context.Context, artifactIDs []string, texts []docs.AskedText, withBlocks bool) ([]ArtifactText, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	type textRead struct {
		references map[string]model.BlockReferences
		embedding  map[string]string
		version    *int
		unsettled  bool
	}
	reads := make([]textRead, len(texts))
	batch := &pgx.Batch{}
	for index, artifactID := range artifactIDs {
		if withBlocks {
			batch.Queue(blockReferencesStatement, artifactID).Query(func(rows pgx.Rows) error {
				var err error
				reads[index].references, err = scanBlockReferences(rows)
				return err
			})
			refs.QueueBlockEmbeddingStates(batch, refs.DocumentWindowKind, artifactID, &reads[index].embedding)
		}
		// kept for one release: stored-ask-state
		batch.Queue(versionOfTextStatement, artifactID, texts[index].Kept).QueryRow(func(row pgx.Row) error {
			var err error
			reads[index].version, reads[index].unsettled, err = scanVersionOfText(row)
			return err
		})
	}
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	if err := tx.Rollback(ctx); err != nil {
		return nil, err
	}
	for index, artifactID := range artifactIDs {
		read := &reads[index]
		// kept for one release: stored-ask-state
		if read.unsettled, err = s.textIsUnsettled(ctx, artifactID, texts[index].Kept, read.version, read.unsettled); err != nil {
			return nil, err
		}
	}
	answers := make([]ArtifactText, len(texts))
	for index, text := range texts {
		read := &reads[index]
		var blocks *[]model.ArtifactBlock
		if withBlocks {
			describeBlocksFrom(text.Blocks, read.references, read.embedding)
			blocks = textBlocks(text.Blocks)
		}
		answers[index] = answeredText(text, blocks, read.version, read.unsettled)
	}
	return answers, nil
}

func (s *Server) DocumentBlocks(ctx context.Context, artifactID, place string) ([]model.ArtifactBlock, error) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return s.artifactBlocksAtTheCut(ctx, artifactID, place)
	}
	blocks, err := s.Deps.Docs.Blocks(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if err := s.describeBlocks(ctx, artifactID, blocks); err != nil {
		return nil, err
	}
	return blocks, nil
}

func (s *Server) describeBlocks(ctx context.Context, artifactID string, blocks []model.ArtifactBlock) error {
	references, err := s.blockReferences(ctx, artifactID)
	if err != nil {
		return err
	}
	embedding, err := refs.BlockEmbeddingStates(ctx, s.Deps.Store.Pool, refs.DocumentWindowKind, artifactID)
	if err != nil {
		return err
	}
	describeBlocksFrom(blocks, references, embedding)
	return nil
}

func describeBlocksFrom(blocks []model.ArtifactBlock, references map[string]model.BlockReferences, embedding map[string]string) {
	for index := range blocks {
		counts := references[blocks[index].ID]
		for _, descendantID := range blocks[index].DescendantIDs {
			descendant := references[descendantID]
			counts.Comments += descendant.Comments
			counts.Asks += descendant.Asks
		}
		blocks[index].References = counts
		blocks[index].Embedding = core.BlockEmbedding(embedding, blocks[index].ID)
	}
}

var blockReferencesStatement = `
		select anchor_block_id,
		       count(*) filter (where kind = 'comment'),
		       count(*) filter (where kind = 'ask')
		from (
			select anchor->>'block_id' as anchor_block_id, 'comment' as kind
			from comments
			where anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null and anchor->>'block_id' <> ''
			union all
			select anchor->>'block_id' as anchor_block_id, 'ask' as kind
			from ` + askrows.Judged(askrows.Anchor) + ` a
			where anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null and anchor->>'block_id' <> ''
		) anchored
		group by anchor_block_id
	`

func (s *Server) blockReferences(ctx context.Context, artifactID string) (map[string]model.BlockReferences, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, blockReferencesStatement, artifactID)
	if err != nil {
		return nil, fmt.Errorf("list block references: %w", err)
	}
	return scanBlockReferences(rows)
}

func scanBlockReferences(rows pgx.Rows) (map[string]model.BlockReferences, error) {
	defer rows.Close()

	references := make(map[string]model.BlockReferences)
	for rows.Next() {
		var blockID string
		var comments, asks int
		if err := rows.Scan(&blockID, &comments, &asks); err != nil {
			return nil, fmt.Errorf("scan block references: %w", err)
		}
		references[blockID] = model.BlockReferences{Comments: comments, Asks: asks}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate block references: %w", err)
	}
	return references, nil
}
