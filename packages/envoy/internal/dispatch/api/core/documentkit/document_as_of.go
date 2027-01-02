package documentkit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var versionAtTheCutStatement = `
		select v.number, coalesce(` + versions.TextOf("v") + `, ''), coalesce(` + versions.SchemaVersionOf("v") + `, 0), v.document_token,
			` + versions.IsLost("v") + `
		from artifact_versions v where v.artifact_id = $1 and ($2 = 0 or v.number = $2)
		order by v.number desc limit 1`

func blocksAtTheCutSQL(column, condition string) string {
	return `
		select t.block_id, held.` + column + `
		from (select max(v.number) as number from artifact_versions v
			where v.artifact_id = $1 and ($2 = 0 or v.number = $2)) n
		cross join lateral (
			select distinct on (b.block_id) b.block_id, b.version, b.present
			from document_block_history b
			where b.artifact_id = $1 and b.version <= n.number
			order by b.block_id, b.version desc
		) t
		cross join lateral (
			-- offset 0 has to stay. Without it Postgres may test the condition on every old row of the
			-- document first, and then pick the rows again for each row that meets it.
			select h.` + column + ` from document_block_history h
			where h.artifact_id = $1 and h.block_id = t.block_id and h.version = t.version` + condition + `
			offset 0
		) held
		where t.present
		  and exists (select 1 from document_indexed_versions i where i.artifact_id = $1 and i.version = n.number)`
}

var (
	blockDigestsAtTheCutStatement = blocksAtTheCutSQL("text_sha256", "")
	CheckTextsAtTheCutStatement   = blocksAtTheCutSQL("text", ` and h.opening ~ '^:{3,}check\{'`)
)

// VersionAtTheCutRefusals are more with each refusal that a route gives because it reads VersionAtTheCut.
func VersionAtTheCutRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return core.DocumentRefusals(append(more,
		apicode.Refusal{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
		apicode.Refusal{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured})...)
}

func (s *Server) VersionAtTheCut(ctx context.Context, q core.Queryer, artifactID string, version int, blocks string) (versions.Stored, *string, map[string]string, error) {
	var number int
	var stored versions.Stored
	var token *string
	var typeless bool
	var recorded map[string]string
	batch := &pgx.Batch{}
	batch.Queue(versionAtTheCutStatement, artifactID, version).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&number, &stored.Text, &stored.SchemaVersion, &token, &typeless); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	if blocks != "" {
		recorded = map[string]string{}
		batch.Queue(blocks, artifactID, version).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var id, value string
				if err := rows.Scan(&id, &value); err != nil {
					return err
				}
				recorded[id] = value
			}
			return rows.Err()
		})
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return versions.Stored{}, nil, nil, err
	}
	if typeless {
		return versions.Stored{}, nil, nil, s.BytelessVersionRefusal(artifactID, number, nil)
	}
	return stored, token, recorded, nil
}

func (s *Server) artifactTextAtTheCut(ctx context.Context, artifactID, place string, blocks, kept bool) (docs.AskedText, *[]model.ArtifactBlock, error) {
	statement := ""
	if blocks {
		statement = blockDigestsAtTheCutStatement
	}
	stored, token, digests, err := s.VersionAtTheCut(ctx, s.Deps.Store.Pool, artifactID, 0, statement)
	if err != nil {
		return docs.AskedText{}, nil, fmt.Errorf("read the version of document %s at the cut: %w", artifactID, err)
	}
	if token == nil {
		asof.LeaveOut(ctx, place+"/token")
	}
	text, err := s.Deps.Docs.VersionAskedText(ctx, artifactID, stored, blocks, kept)
	if err != nil {
		return docs.AskedText{}, nil, fmt.Errorf("read the text of document %s at the cut: %w", artifactID, err)
	}
	text.Token = core.Deref(token)
	if !blocks {
		return text, nil, nil
	}
	listed := text.Blocks
	if listed == nil {
		listed = []model.ArtifactBlock{}
	}
	blocksAtTheCut(ctx, text.Markdown, listed, digests, place+"/blocks")
	return text, &listed, nil
}

func (s *Server) artifactBlocksAtTheCut(ctx context.Context, artifactID, place string) ([]model.ArtifactBlock, error) {
	stored, _, digests, err := s.VersionAtTheCut(ctx, s.Deps.Store.Pool, artifactID, 0, blockDigestsAtTheCutStatement)
	if err != nil {
		return nil, fmt.Errorf("read the version of document %s at the cut: %w", artifactID, err)
	}
	rendered, blocks, err := docs.VersionRenderingBlocks(stored)
	if err != nil {
		return nil, err
	}
	blocksAtTheCut(ctx, rendered, blocks, digests, place)
	return blocks, nil
}

func blocksAtTheCut(ctx context.Context, markdown string, blocks []model.ArtifactBlock, digests map[string]string, place string) {
	if len(blocks) == 0 {
		return
	}
	asof.LeaveOut(ctx, place+"/*/token", place+"/*/embedding", place+"/*/references")
	offsets := make([]pmdoc.BlockOffset, len(blocks))
	for index, block := range blocks {
		offsets[index] = pmdoc.BlockOffset{Type: block.Type, From: block.From, To: block.To}
	}
	// A list that changed only its marker keeps the digest of the text it had before.
	firstMarker := refs.FirstMarkerSum(markdown, offsets)
	digestOf := make([]string, len(blocks))
	untyped := make(map[string]int, len(blocks))
	for index := range blocks {
		if pmdoc.IsTypedBlock(blocks[index].Type) {
			delete(digests, blocks[index].ID)
			continue
		}
		digestOf[index] = firstMarker(refs.BlockTextSum(markdown[blocks[index].From:blocks[index].To]))
		untyped[digestOf[index]]++
	}
	holders := make(map[string][]string, len(digests))
	for id, digest := range digests {
		digest = firstMarker(digest)
		holders[digest] = append(holders[digest], id)
	}
	at := asof.ElementsOf(place)
	for index := range blocks {
		block := &blocks[index]
		block.Token = ""
		if block.Table != nil {
			tableAtTheCut(ctx, block.Table, at(index))
		}
		if pmdoc.IsTypedBlock(block.Type) {
			continue
		}
		if ids := holders[digestOf[index]]; len(ids) == 1 && untyped[digestOf[index]] == 1 {
			block.ID = ids[0]
			continue
		}
		block.ID = ""
		asof.LeaveOut(ctx, at(index)+"/id")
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
		asof.LeaveOut(ctx, place+"/table/rows/*/id")
	}
	if cells {
		asof.LeaveOut(ctx, place+"/table/rows/*/cells/*/id")
	}
}

const reviewPinBackfill = "backfill"

func ApprovalAtTheCut(ctx context.Context, approval *model.ArtifactApproval, place string) {
	if approval == nil {
		return
	}
	if approval.DocumentsUnknown {
		asof.LeaveOut(ctx, place+"/approval/documents")
	}
	if backfillPinned(approval) {
		asof.LeaveOut(ctx, place+"/approval/content_sha256", place+"/approval/content_sha256_source")
	}
}

func backfillPinned(approval *model.ArtifactApproval) bool {
	return approval.ContentSHA256Source != nil && *approval.ContentSHA256Source == reviewPinBackfill
}
