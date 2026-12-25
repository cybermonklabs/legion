package api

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
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *server) getCommentBlocks(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	s.writeItemBlocks(w, r, refs.ItemComment)
}

func (s *server) getMessageBlocks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.readableMessageThread(w, r); !ok {
		return
	}
	s.writeItemBlocks(w, r, refs.ItemMessage)
}

func (s *server) writeItemBlocks(w http.ResponseWriter, r *http.Request, kind refs.ItemKind) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	answer, err := s.itemBlocks(r.Context(), who, kind, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.withItemBlockTrees(r, &answer)
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) itemBlocks(ctx context.Context, who model.Actor, kind refs.ItemKind, id string) (displaymodel.ItemBlocks, error) {
	q := s.deps.Store.Pool
	stored, err := readItemBlockRows(ctx, q, kind, id)
	if err != nil {
		return displaymodel.ItemBlocks{}, err
	}
	item, found, err := refs.Node(ctx, q, who, string(kind), id, false)
	if err != nil {
		return displaymodel.ItemBlocks{}, err
	}
	if !found {
		return displaymodel.ItemBlocks{}, pgx.ErrNoRows
	}
	answer, err := buildItemBlocks(kind, id, stored, item)
	if err != nil || !answer.Indexed {
		return answer, err
	}
	embedding, err := refs.BlockEmbeddingStates(ctx, q, kind.WindowKind(), kind.WindowOwnerKey(id))
	if err != nil {
		return displaymodel.ItemBlocks{}, err
	}
	applyBlockEmbeddings(answer.Blocks, embedding)
	return answer, nil
}

type queuedCommentBlocks struct {
	id        string
	stored    storedItemBlocks
	item      model.GraphNode
	embedding map[string]string
}

func queueCommentBlocks(ctx context.Context, b *pgx.Batch, who model.Actor, id string) *queuedCommentBlocks {
	const kind = refs.ItemComment
	read := &queuedCommentBlocks{id: id}
	b.Queue(itemBlockRowsQueries[kind], id).QueryRow(func(row pgx.Row) error {
		var err error
		read.stored, err = scanItemBlockRows(ctx, row, kind, id)
		return err
	})
	refs.QueueCommentNode(b, who, id, &read.item)
	return read
}

// queueEmbedding queues the read of the comment's blocks' embedding states, which names the
// comment, for the stage after the one queueCommentBlocks filled: QueueCommentNode has refused a
// comment the reader may not see by then, so nothing more naming it is sent, as itemBlocks reads
// the states only after refs.Node found the comment.
func (read *queuedCommentBlocks) queueEmbedding(b *pgx.Batch) {
	if read == nil {
		return
	}
	const kind = refs.ItemComment
	refs.QueueBlockEmbeddingStates(b, kind.WindowKind(), kind.WindowOwnerKey(read.id), &read.embedding)
}

func (read *queuedCommentBlocks) answer() (*displaymodel.ItemBlocks, error) {
	if read == nil {
		return nil, nil
	}
	answer, err := buildItemBlocks(refs.ItemComment, read.id, read.stored, read.item)
	if err != nil {
		return nil, err
	}
	if answer.Indexed {
		applyBlockEmbeddings(answer.Blocks, read.embedding)
	}
	return &answer, nil
}

// buildItemBlocks is the answer of the blocks of item id of kind, the node item, from stored, its
// stored body, block state and block rows, without the blocks' embedding states
// (applyBlockEmbeddings).
func buildItemBlocks(kind refs.ItemKind, id string, stored storedItemBlocks, item model.GraphNode) (displaymodel.ItemBlocks, error) {
	answer := displaymodel.ItemBlocks{Item: item, Blocks: []displaymodel.ItemBlock{}}
	if kind == refs.ItemComment {
		revision := stored.commentRevision()
		answer.Revision = &revision
	}
	indexed, ok, err := indexedBlocks(kind, id, stored)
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
		}
	}
	answer.Indexed, answer.Blocks = true, blocks
	return answer, nil
}

func applyBlockEmbeddings(blocks []displaymodel.ItemBlock, embedding map[string]string) {
	for index := range blocks {
		blocks[index].Embedding = blockEmbedding(embedding, blocks[index].ID)
	}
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

func blockEmbedding(states map[string]string, blockID string) string {
	if state, covered := states[blockID]; covered {
		return state
	}
	return model.BlockNotEmbedded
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

var itemBlockRowsQueries = map[refs.ItemKind]string{
	refs.ItemComment: `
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
		where c.id = $1`,
	refs.ItemMessage: `
		select m.body, null::integer, st.owed_at is not null, st.body_sha256,
		       b.ids, b.types, b.sums, b.positions, null::integer[], null::timestamptz[], null::jsonb
		from messages m
		left join message_block_state st on st.message_id = m.id
		cross join lateral (
			select array_agg(block_id order by position) as ids, array_agg(type order by position) as types,
			       array_agg(text_sha256 order by position) as sums, array_agg(position order by position) as positions
			from message_blocks where message_id = m.id and position is not null
		) b
		where m.id = $1`,
}

func readItemBlockRows(ctx context.Context, q queryer, kind refs.ItemKind, id string) (storedItemBlocks, error) {
	return scanItemBlockRows(ctx, q.QueryRow(ctx, itemBlockRowsQueries[kind], id), kind, id)
}

func scanItemBlockRows(ctx context.Context, row pgx.Row, kind refs.ItemKind, id string) (storedItemBlocks, error) {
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
		return storedItemBlocks{}, fmt.Errorf("read the blocks of %s %s: %w", kind, id, err)
	}
	for index := range ids {
		row := itemBlockRow{blockID: ids[index], nodeType: types[index], textSHA256: sums[index], position: positions[index]}
		if revisions != nil {
			row.changedRevision, row.changedAt = revisions[index], ats[index]
		}
		stored.rows = append(stored.rows, row)
	}
	if kind == refs.ItemComment && viewerHidesRows(ctx) {
		var author model.Actor
		if err := json.Unmarshal(authorJSON, &author); err != nil {
			return storedItemBlocks{}, fmt.Errorf("read the author of comment %s: %w", id, err)
		}
		if contracts.IsDispatchStatusCommentActor(author.Kind, author.ID) {
			if body, changed := contracts.RedactDispatchStatusComment(stored.body, projectSeen(ctx)); changed {
				stored.originalBody, stored.body = stored.body, body
			}
		}
	}
	return stored, nil
}
