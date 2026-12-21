package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// getCommentBlocks answers GET /api/v1/comments/{id}/blocks: the comment's current blocks, read as
// GET /api/v1/comments/{id} reads the comment (itemBlocks). The session rule admits a read of a post
// of a direct conversation (admitsDirectPostRead), the shared agent token naming the conversation's
// session among its readers, so the post's node is read as that session, whom the reference reads'
// party rule admits as well.
func (s *server) getCommentBlocks(w http.ResponseWriter, r *http.Request) {
	if !s.admitsDirectPostRead(w, r) {
		return
	}
	if !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	_, session, _, _, err := s.directPostOwner(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if session != nil {
		who = model.Actor{Kind: "session", ID: *session, Proven: true}
	}
	s.writeItemBlocks(w, r, refs.ItemComment, who)
}

// getMessageBlocks answers GET /api/v1/messages/{id}/blocks: the message's current blocks, under
// the read rule of GET /api/v1/messages/{id} (readableMessageThread), so a session reads the blocks
// of a direct message only in a conversation it is in.
func (s *server) getMessageBlocks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.readableMessageThread(w, r); !ok {
		return
	}
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	s.writeItemBlocks(w, r, refs.ItemMessage, who)
}

func (s *server) writeItemBlocks(w http.ResponseWriter, r *http.Request, kind refs.ItemKind, who model.Actor) {
	answer, err := s.itemBlocks(r.Context(), s.deps.Store.Pool, who, kind, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// itemBlocks is comment or message id's blocks as the blocks routes answer them, read through q:
// the pool, or the transaction a comment's read reads the comment in (readCommentThreadWithBlocks),
// so that its body and its blocks are of one snapshot. A read never indexes: an item owed an
// index, or whose index was made from another body than the one it stores, answers Indexed false
// and no blocks, and the dashboard's editor then edits without carrying block ids. Each block's
// text, From and To are its place in the stored body (indexedBlocks).
func (s *server) itemBlocks(ctx context.Context, q queryer, who model.Actor, kind refs.ItemKind, id string) (model.ItemBlocks, error) {
	stored, err := readItemBlockRows(ctx, q, kind, id)
	if err != nil {
		return model.ItemBlocks{}, err
	}
	item, found, err := refs.Node(ctx, q, who, string(kind), id, false)
	if err != nil {
		return model.ItemBlocks{}, err
	}
	if !found {
		// Deleted between the two reads.
		return model.ItemBlocks{}, pgx.ErrNoRows
	}
	answer := model.ItemBlocks{Item: item, Blocks: []model.ItemBlock{}}
	if kind == refs.ItemComment {
		revision := stored.commentRevision()
		answer.Revision = &revision
	}
	indexed, ok, err := indexedBlocks(kind, id, stored)
	if err != nil {
		return model.ItemBlocks{}, err
	}
	if !ok {
		return answer, nil
	}
	blocks := make([]model.ItemBlock, len(indexed))
	for index, block := range indexed {
		blocks[index] = model.ItemBlock{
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
	embedding, err := refs.BlockEmbeddingStates(ctx, q, kind.WindowKind(), kind.WindowOwnerKey(id))
	if err != nil {
		return model.ItemBlocks{}, err
	}
	for index := range blocks {
		blocks[index].Embedding = blockEmbedding(embedding, blocks[index].ID)
	}
	answer.Indexed, answer.Blocks = true, blocks
	return answer, nil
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
// blocks place them so: itemBlocks, and the body a comment's editor reads (readCommentBody).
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
		counted, err := itemblocks.UTF16Offset(stored.body[byteAt:], byteOffset-byteAt)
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
// (model.ItemBlock), though message_blocks.changed_at stands at the edit that last rewrote the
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
	var stored storedItemBlocks
	var ids, types, sums []string
	var positions []int
	var revisions []*int
	var ats []*time.Time
	err := q.QueryRow(ctx, itemBlockRowsQueries[kind], id).Scan(&stored.body, &stored.revision, &stored.owed, &stored.bodySHA256,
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
