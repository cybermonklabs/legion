package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// getCommentBlocks answers GET /api/v1/comments/{id}/blocks: the comment's current blocks, read as
// GET /api/v1/comments/{id} reads the comment (itemBlocks).
func (s *server) getCommentBlocks(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	s.writeItemBlocks(w, r, refs.ItemComment)
}

// getMessageBlocks answers GET /api/v1/messages/{id}/blocks: the message's current blocks, under
// the read rule of GET /api/v1/messages/{id} (readableMessageThread), so a session reads the blocks
// of a direct message only in a conversation it is in.
func (s *server) getMessageBlocks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.readableMessageThread(w, r); !ok {
		return
	}
	s.writeItemBlocks(w, r, refs.ItemMessage)
}

// writeItemBlocks answers the blocks read of the post the path's {id} names. Each block carries
// the display tree of its text, read as the piece of the body it is, for a caller that sent the
// header and for no other (withItemBlockTrees).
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

// itemBlocks is comment or message id's blocks as the blocks routes answer them, read on the pool.
// A comment's thread read queues the same reads (queueCommentBlocks, queueEmbedding), so that its
// body and its blocks are of one snapshot. A read never indexes: an item owed an index, or whose
// index was made from another body than the one it stores, answers Indexed false and no blocks,
// and the dashboard's editor then edits without carrying block ids. Each block's text, From and To
// are its place in the stored body (indexedBlocks).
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
		// Deleted between the two reads.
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

func queueCommentBlocks(b *pgx.Batch, who model.Actor, id string) *queuedCommentBlocks {
	const kind = refs.ItemComment
	read := &queuedCommentBlocks{id: id}
	b.Queue(itemBlockRowsQueries[kind], id).QueryRow(func(row pgx.Row) error {
		var err error
		read.stored, err = scanItemBlockRows(row, kind, id)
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

// placedBlock is one current block of an item as its stored body holds it: its block row, its
// whole text, and where it starts and ends in the body, in UTF-16 code units (a JavaScript string
// index).
type placedBlock struct {
	row      itemBlockRow
	text     string
	from, to int
}

// indexedBlocks is the current blocks of item id of kind as stored holds them, and false, with
// none, where the item reads as not indexed: owed an index, indexed from another body than the one
// it stores, or with a split that disagrees with its rows. Each block is the stored body's split
// (itemblocks.Split) paired with the item's current block rows by position and identity hash: the
// stored body is the one the index split, so its split holds each indexed block where the row says.
// Were the parser to read the body otherwise since, the two disagree and the item reads as not
// indexed, as an owed one does, until the reconciliation indexes it again. Both reads of an item's
// blocks place them so: buildItemBlocks, and the body a comment's editor reads (readCommentBody).
func indexedBlocks(kind refs.ItemKind, id string, stored storedItemBlocks) ([]placedBlock, bool, error) {
	if stored.owed || stored.bodySHA256 == nil || *stored.bodySHA256 != itemblocks.BodySHA256(stored.body) {
		return nil, false, nil
	}
	split := itemblocks.Split(stored.body)
	if len(split) != len(stored.rows) {
		return nil, false, nil
	}
	blocks := make([]placedBlock, len(split))
	// UTF-16 offsets counted once over the body: each block's offsets from the end of the one before.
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
		if row.position != index || row.textSHA256 != block.Hash {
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

// blockEmbedding is where the states refs.BlockEmbeddingStates read put block blockID: a block
// no window covers is in no window's covers and so in no entry of the map.
func blockEmbedding(states map[string]string, blockID string) string {
	if state, covered := states[blockID]; covered {
		return state
	}
	return model.BlockNotEmbedded
}

// storedItemBlocks is an item's stored body, its block state (revision a comment's, nil for a
// message or with no state row), and its current block rows in body order.
type storedItemBlocks struct {
	body       string
	revision   *int
	owed       bool
	bodySHA256 *string
	rows       []itemBlockRow
}

// commentRevision is a comment's revision as stored holds it: its block state row's, 0 while no
// block-aware build indexed it.
func (stored storedItemBlocks) commentRevision() int {
	if stored.revision == nil {
		return 0
	}
	return *stored.revision
}

// itemBlockRow is one current block row of an item; a message's query reads neither changed
// fact, since a message records no revisions and its blocks route answers neither
// (displaymodel.ItemBlock), though message_blocks.changed_at stands at the edit that last rewrote the
// block and the block's graph node carries it (refs/item_block_nodes.go).
type itemBlockRow struct {
	blockID, nodeType, textSHA256 string
	position                      int
	changedRevision               *int
	changedAt                     *time.Time
}

// itemBlockRowsQueries reads an item, its state and its current blocks in one statement, so one
// snapshot holds the body, the hash it was indexed from and the rows that index wrote. It answers
// one row: the blocks' columns are arrays in body order, null when the item holds no current
// block.
var itemBlockRowsQueries = map[refs.ItemKind]string{
	refs.ItemComment: `
		select c.body, st.revision, st.owed_at is not null, st.body_sha256,
		       b.ids, b.types, b.sums, b.positions, b.revisions, b.ats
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
		       b.ids, b.types, b.sums, b.positions, null::integer[], null::timestamptz[]
		from messages m
		left join message_block_state st on st.message_id = m.id
		cross join lateral (
			select array_agg(block_id order by position) as ids, array_agg(type order by position) as types,
			       array_agg(text_sha256 order by position) as sums, array_agg(position order by position) as positions
			from message_blocks where message_id = m.id and position is not null
		) b
		where m.id = $1`,
}

// readItemBlockRows reads comment or message id's body, block state and current block rows;
// pgx.ErrNoRows when there is no such item.
func readItemBlockRows(ctx context.Context, q queryer, kind refs.ItemKind, id string) (storedItemBlocks, error) {
	return scanItemBlockRows(q.QueryRow(ctx, itemBlockRowsQueries[kind], id), kind, id)
}

func scanItemBlockRows(row pgx.Row, kind refs.ItemKind, id string) (storedItemBlocks, error) {
	var stored storedItemBlocks
	var ids, types, sums []string
	var positions []int
	var revisions []*int
	var ats []*time.Time
	err := row.Scan(&stored.body, &stored.revision, &stored.owed, &stored.bodySHA256,
		&ids, &types, &sums, &positions, &revisions, &ats)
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
	return stored, nil
}
