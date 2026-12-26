package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var versionAtTheCutStatement = `
		select v.number, coalesce(` + versions.TextOf("v") + `, ''), coalesce(` + versions.SchemaVersionOf("v") + `, 0), v.document_token,
			` + versions.IsFile("v") + ` and v.content is null and v.sha256 is null
		from artifact_versions v where v.artifact_id = $1 and ($2 = 0 or v.number = $2)
		order by v.number desc limit 1`

const blockIndexAtTheCutStatement = `
		select t.block_id, t.text
		from (select max(v.number) as number from artifact_versions v
			where v.artifact_id = $1 and ($2 = 0 or v.number = $2)) n
		cross join lateral (
			select distinct on (b.block_id) b.block_id, b.text
			from document_block_texts b
			where b.artifact_id = $1 and b.version <= n.number
			order by b.block_id, b.version desc
		) t
		where t.text is not null
		  and exists (select 1 from document_indexed_versions i where i.artifact_id = $1 and i.version = n.number)`

func (s *server) versionAtTheCut(ctx context.Context, artifactID string, version int, blocks bool) (versions.Stored, *string, map[string]string, error) {
	var number int
	var stored versions.Stored
	var token *string
	var typeless bool
	var texts map[string]string
	batch := &pgx.Batch{}
	batch.Queue(versionAtTheCutStatement, artifactID, version).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&number, &stored.Text, &stored.SchemaVersion, &token, &typeless); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	if blocks {
		texts = map[string]string{}
		batch.Queue(blockIndexAtTheCutStatement, artifactID, version).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var id, text string
				if err := rows.Scan(&id, &text); err != nil {
					return err
				}
				texts[id] = text
			}
			return rows.Err()
		})
	}
	if err := s.deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return versions.Stored{}, nil, nil, err
	}
	if typeless {
		return versions.Stored{}, nil, nil, s.bytelessVersionRefusal(artifactID, number, nil)
	}
	return stored, token, texts, nil
}

func (s *server) artifactTextAtTheCut(ctx context.Context, artifactID string, blocks, kept bool) (docs.AskedText, *[]model.ArtifactBlock, error) {
	stored, token, recorded, err := s.versionAtTheCut(ctx, artifactID, 0, blocks)
	if err != nil {
		return docs.AskedText{}, nil, fmt.Errorf("read the version of document %s at the cut: %w", artifactID, err)
	}
	if token == nil {
		leaveOut(ctx, "/token")
	}
	original := stored.Text
	stored.Text, err = s.visiblePlanMarkdown(ctx, s.deps.Store.Pool, original)
	if err != nil {
		return docs.AskedText{}, nil, err
	}
	text, err := s.deps.Docs.VersionAskedText(ctx, artifactID, stored, blocks, kept)
	if err != nil {
		return docs.AskedText{}, nil, fmt.Errorf("read the text of document %s at the cut: %w", artifactID, err)
	}
	text.Kept = original
	text.Token = deref(token)
	if !blocks {
		return text, nil, nil
	}
	listed := text.Blocks
	if listed == nil {
		listed = []model.ArtifactBlock{}
	}
	blocksAtTheCut(ctx, text.Markdown, listed, recorded, "/blocks")
	return text, &listed, nil
}

func (s *server) artifactBlocksAtTheCut(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	stored, _, recorded, err := s.versionAtTheCut(ctx, artifactID, 0, true)
	if err != nil {
		return nil, fmt.Errorf("read the version of document %s at the cut: %w", artifactID, err)
	}
	stored.Text, err = s.visiblePlanMarkdown(ctx, s.deps.Store.Pool, stored.Text)
	if err != nil {
		return nil, err
	}
	rendered, blocks, err := docs.VersionRenderingBlocks(stored)
	if err != nil {
		return nil, err
	}
	blocksAtTheCut(ctx, rendered, blocks, recorded, "")
	return blocks, nil
}

func blocksAtTheCut(ctx context.Context, markdown string, blocks []model.ArtifactBlock, recorded map[string]string, place string) {
	if len(blocks) == 0 {
		return
	}
	leaveOut(ctx, place+"/*/token", place+"/*/embedding", place+"/*/references")
	untyped := make(map[string]int, len(blocks))
	for index := range blocks {
		if pmdoc.IsTypedBlock(blocks[index].Type) {
			delete(recorded, blocks[index].ID)
			continue
		}
		untyped[markdown[blocks[index].From:blocks[index].To]]++
	}
	holders := make(map[string][]string, len(recorded))
	for id, text := range recorded {
		holders[text] = append(holders[text], id)
	}
	at := elementsOf(place)
	for index := range blocks {
		block := &blocks[index]
		block.Token = ""
		if block.Table != nil {
			tableAtTheCut(ctx, block.Table, at(index))
		}
		if pmdoc.IsTypedBlock(block.Type) {
			continue
		}
		text := markdown[block.From:block.To]
		if ids := holders[text]; len(ids) == 1 && untyped[text] == 1 {
			block.ID = ids[0]
			continue
		}
		block.ID = ""
		leaveOut(ctx, at(index)+"/id")
	}
}

func tableAtTheCut(ctx context.Context, table *model.BlockTable, place string) {
	cells := false
	for row := range table.Rows {
		table.Rows[row].ID = ""
		for cell := range table.Rows[row].Cells {
			table.Rows[row].Cells[cell].ID = ""
			cells = true
		}
	}
	if len(table.Rows) > 0 {
		leaveOut(ctx, place+"/table/rows/*/id")
	}
	if cells {
		leaveOut(ctx, place+"/table/rows/*/cells/*/id")
	}
}

const reviewPinBackfill = "backfill"

func approvalAtTheCut(ctx context.Context, approval *model.ArtifactApproval, place string) {
	if approval == nil {
		return
	}
	if approval.DocumentsUnknown {
		leaveOut(ctx, place+"/approval/documents")
	}
	if backfillPinned(approval) {
		leaveOut(ctx, place+"/approval/content_sha256", place+"/approval/content_sha256_source")
	}
}

func backfillPinned(approval *model.ArtifactApproval) bool {
	return approval.ContentSHA256Source != nil && *approval.ContentSHA256Source == reviewPinBackfill
}

func approvalsAtTheCut(ctx context.Context, artifacts []model.Artifact) {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return
	}
	at := elementsOf("")
	for index := range artifacts {
		approvalAtTheCut(ctx, artifacts[index].Approval, at(index))
	}
}
