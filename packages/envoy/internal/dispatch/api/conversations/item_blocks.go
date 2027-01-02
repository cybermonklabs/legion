package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *Server) getCommentBlocks(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	if !s.AdmitsDirectPostRead(w, r) {
		return
	}
	if err := s.refuseUnreadOpening(r, core.Errorf(apicode.NotFound, "message not found")); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	who, err := s.postGraphReader(r.Context(), who, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeItemBlocks(w, r, refs.ItemComment, who)
}

func (s *Server) getMessageBlocks(w http.ResponseWriter, r *http.Request) {
	s.getCommentBlocks(w, conversationkit.AsMessageRoute(r, true))
}

func (s *Server) writeItemBlocks(w http.ResponseWriter, r *http.Request, kind refs.ItemKind, who model.Actor) {
	answer, err := s.itemBlocks(r.Context(), who, kind, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.withItemBlockTrees(r, &answer)
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) itemBlocks(ctx context.Context, who model.Actor, kind refs.ItemKind, id string) (displaymodel.ItemBlocks, error) {
	var b pgx.Batch
	read, err := s.queueItemBlocks(ctx, &b, who, kind, id)
	if err != nil {
		return displaymodel.ItemBlocks{}, err
	}
	if err := s.Deps.Store.Pool.SendBatchInOneTrip(ctx, &b).Close(); err != nil {
		return displaymodel.ItemBlocks{}, err
	}
	return read.answer()
}

type queuedItemBlocks struct {
	kind      refs.ItemKind
	id        string
	stored    storedItemBlocks
	item      func() (model.GraphNode, bool)
	embedding map[string]string
}

func (s *Server) queueItemBlocks(ctx context.Context, b *pgx.Batch, who model.Actor, kind refs.ItemKind, id string) (*queuedItemBlocks, error) {
	read := &queuedItemBlocks{kind: kind, id: id}
	b.Queue(itemBlockRowsQuery, id).QueryRow(func(row pgx.Row) error {
		var err error
		read.stored, err = scanItemBlockRows(ctx, row, id)
		return err
	})
	var err error
	if read.item, err = refs.QueueItemNode(b, who, kind, id); err != nil {
		return nil, err
	}
	refs.QueueBlockEmbeddingStates(b, kind.WindowKind(), kind.WindowOwnerKey(id), &read.embedding)
	return read, nil
}

func (read *queuedItemBlocks) answer() (displaymodel.ItemBlocks, error) {
	item, found := read.item()
	if !found {
		return displaymodel.ItemBlocks{}, pgx.ErrNoRows
	}
	answer := displaymodel.ItemBlocks{Item: item, Blocks: []displaymodel.ItemBlock{}}
	if read.kind == refs.ItemComment {
		revision := read.stored.commentRevision()
		answer.Revision = &revision
	}
	indexed, ok, err := indexedBlocks(read.kind, read.id, read.stored)
	if err != nil {
		return displaymodel.ItemBlocks{}, err
	}
	if !ok {
		return answer, nil
	}
	blocks := make([]displaymodel.ItemBlock, len(indexed))
	for index, block := range indexed {
		blocks[index] = displaymodel.ItemBlock{
			ID:              block.row.blockID,
			Type:            block.row.nodeType,
			Text:            block.text,
			Ref:             refs.BlockRef(item.Ref, block.row.blockID),
			From:            block.from,
			To:              block.to,
			ChangedRevision: block.row.changedRevision,
			ChangedAt:       block.row.changedAt,
			Embedding:       core.BlockEmbedding(read.embedding, block.row.blockID),
		}
	}
	answer.Indexed, answer.Blocks = true, blocks
	return answer, nil
}

type placedBlock struct {
	row      itemBlockRow
	text     string
	from, to int
}

func indexedBlocks(kind refs.ItemKind, id string, stored storedItemBlocks) ([]placedBlock, bool, error) {
	indexedBody := stored.body
	if stored.originalBody != "" {
		indexedBody = stored.originalBody
	}
	if stored.owed || stored.bodySHA256 == nil || *stored.bodySHA256 != itemblocks.BodySHA256(indexedBody) {
		return nil, false, nil
	}
	indexed := itemblocks.Split(indexedBody)
	split := indexed
	if stored.originalBody != "" {
		split = itemblocks.Split(stored.body)
	}
	if len(indexed) != len(stored.rows) {
		return nil, false, nil
	}
	if len(split) != len(stored.rows) {
		return nil, false, nil
	}
	blocks := make([]placedBlock, len(split))
	byteAt, unitAt := 0, 0
	units := func(byteOffset int) (int, error) {
		counted, err := text.WriteOffset16(stored.body[byteAt:], byteOffset-byteAt)
		if err != nil {
			return 0, fmt.Errorf("the offset of a block of %s %s: %w", kind, id, err)
		}
		byteAt, unitAt = byteOffset, unitAt+counted
		return unitAt, nil
	}
	for index, block := range split {
		row := stored.rows[index]
		if row.position != index || row.textSHA256 != indexed[index].Hash {
			return nil, false, nil
		}
		from, err := units(block.From)
		if err != nil {
			return nil, false, err
		}
		to, err := units(block.To)
		if err != nil {
			return nil, false, err
		}
		blocks[index] = placedBlock{row: row, text: block.Text, from: from, to: to}
	}
	return blocks, true, nil
}

type storedItemBlocks struct {
	body         string
	originalBody string
	revision     *int
	owed         bool
	bodySHA256   *string
	rows         []itemBlockRow
}

func (stored storedItemBlocks) commentRevision() int {
	if stored.revision == nil {
		return 0
	}
	return *stored.revision
}

type itemBlockRow struct {
	blockID, nodeType, textSHA256 string
	position                      int
	changedRevision               *int
	changedAt                     *time.Time
}

const itemBlockRowsQuery = `
		select c.body, st.revision, st.owed_at is not null, st.body_sha256,
		       b.ids, b.types, b.sums, b.positions, b.revisions, b.ats, c.author
		from comments c
		left join comment_block_state st on st.comment_id = c.id
		cross join lateral (
			select array_agg(block_id order by position) as ids, array_agg(type order by position) as types,
			       array_agg(text_sha256 order by position) as sums, array_agg(position order by position) as positions,
			       array_agg(changed_revision order by position) as revisions, array_agg(changed_at order by position) as ats
			from comment_blocks where comment_id = c.id and position is not null
		) b
		where c.id = $1`

func scanItemBlockRows(ctx context.Context, row pgx.Row, id string) (storedItemBlocks, error) {
	var stored storedItemBlocks
	var ids, types, sums []string
	var positions []int
	var revisions []*int
	var ats []*time.Time
	var authorJSON []byte
	err := row.Scan(&stored.body, &stored.revision, &stored.owed, &stored.bodySHA256,
		&ids, &types, &sums, &positions, &revisions, &ats, &authorJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedItemBlocks{}, err
	}
	if err != nil {
		return storedItemBlocks{}, fmt.Errorf("read the blocks of comment %s: %w", id, err)
	}
	for index := range ids {
		stored.rows = append(stored.rows, itemBlockRow{
			blockID: ids[index], nodeType: types[index], textSHA256: sums[index], position: positions[index],
			changedRevision: revisions[index], changedAt: ats[index],
		})
	}
	if core.ViewerHidesRows(ctx) {
		var author model.Actor
		if err := json.Unmarshal(authorJSON, &author); err != nil {
			return storedItemBlocks{}, fmt.Errorf("read the author of comment %s: %w", id, err)
		}
		if contracts.IsDispatchStatusCommentActor(author.Kind, author.ID) {
			if body, changed := contracts.RedactDispatchStatusComment(stored.body, core.ProjectSeen(ctx)); changed {
				stored.originalBody, stored.body = stored.body, body
			}
		}
	}
	return stored, nil
}
