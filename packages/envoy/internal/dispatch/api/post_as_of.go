package api

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Comments and messages at a cut. The comment and message routes run their present statements
// under the cut, and the shadows give each post as it stood then: its body at the cut, its
// present delete mark (decision 14), and each delivery attempt with the state that its receipt or
// reply event at the cut gives. A comment's mentions are the rows its creating transaction wrote,
// which no write changes. These are the parts of a post that the records at the cut do not give.
// The comment and message routes, and the threads of the ask routes, leave them out (leaveOut).

// undatedCommentAttempt and undatedMessageAttempt are the members of a delivery attempt that no
// receipt or reply event at the cut dates, which a past-time answer leaves out (reason E,
// asof.UndatedCommentAttempt): the state, the members that a send writes with the state, and the
// delivery mode and the session that a send resolves with no event. The shadows give such an
// attempt the empty state and the defaults of those members (commentDeliveriesShadow,
// messageDeliveriesShadow in asof). Each settle of an attempt writes its receipt in its
// transaction (settleDeliveryAttempt, the delivery sweep, the outbox's abandoned mentions, a
// delete's settle), so an attempt that no receipt dates at the cut was not settled then: it held
// no error and was no duplicate, and the answer gives those two.
var (
	undatedCommentAttempt = asof.UndatedCommentAttempt()
	undatedMessageAttempt = asof.UndatedMessageAttempt()
)

// elementsOf names element index of the array at prefix in an answer: "" for an answer that is a
// list, /replies for a thread's replies.
func elementsOf(prefix string) func(index int) string {
	return func(index int) string { return prefix + "/" + strconv.Itoa(index) }
}

// deletedSinceTheCut reports whether a post whose present delete mark is deletedAt was deleted
// after cut. Such a post reads at the cut as deleted, with no part of its body (decision 14). A
// post deleted at or before the cut was deleted at the cut, and its empty body is its body then.
func deletedSinceTheCut(deletedAt *time.Time, cut asof.Cut) bool {
	return deletedAt != nil && deletedAt.After(cut.Time())
}

// leaveOutUndatedAttempts names, of each of a post's attempts whose state (state) is empty, which
// is an attempt that no event at the cut dates, the members of it at place/deliveries/<n>.
func leaveOutUndatedAttempts[Attempt any](ctx context.Context, place string, attempts []Attempt, state func(Attempt) string, members []string) {
	for index, attempt := range attempts {
		if state(attempt) != "" {
			continue
		}
		at := place + "/deliveries/" + strconv.Itoa(index) + "/"
		named := make([]string, len(members))
		for member := range members {
			named[member] = at + members[member]
		}
		leaveOut(ctx, named...)
	}
}

// idsReadAtTheCut runs statement, an asof statement over ids ($1) and the cut ($2) that answers
// ids, and answers the set it read.
func (s *server) idsReadAtTheCut(ctx context.Context, statement string, ids []string, cut asof.Cut) (map[string]bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, statement, ids, cut.Time())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanIDsAtTheCut(rows)
}

func queueIDsAtTheCut(b *pgx.Batch, statement string, ids []string, cut asof.Cut, result *map[string]bool) {
	if ids == nil {
		ids = []string{}
	}
	b.Queue(statement, ids, cut.Time()).Query(func(rows pgx.Rows) error {
		var err error
		*result, err = scanIDsAtTheCut(rows)
		return err
	})
}

func scanIDsAtTheCut(rows pgx.Rows) (map[string]bool, error) {
	read := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		read[id] = true
	}
	return read, rows.Err()
}

// commentsAtTheCut names what a past-time answer leaves out of each of comments, the comment at
// the place that at(index) names in the answer:
//   - body, of a comment that its author deleted after the cut (deletedSinceTheCut), and of a
//     comment whose body at the cut no record holds (reason T,
//     asof.CommentBodiesNotGivenStatement). The shadow gives each of them the empty body;
//   - the text of the block that the comment replies to, whether it is removed and, where the
//     answer carries display trees (trees), the text's tree, which no record gives at the cut but
//     of a deleted post (replyBlocksAtTheCut);
//   - the members of each delivery attempt that no event at the cut dates (undatedCommentAttempt);
//   - whether the mark of the comment's anchor was gone, where the shadow gives the anchor as not
//     orphaned and a write with no event that dates it may have orphaned the anchor before the cut
//     (reason E, asof.CommentAnchorsOrphanedNotGivenStatement);
//   - the block id of the comment's anchor, where the shadow gives an anchor that names no block
//     and the backfill of anchor blocks may have written its block id before the cut with no
//     event (reason E, asof.CommentAnchorBlocksNotGivenStatement).
//
// It answers the ids of the comments whose anchor's block id it left out: the read of one comment
// leaves out the place of that comment's block too (getComment, anchorAtTheCut). A request at no
// cut leaves out nothing.
func (s *server) commentsAtTheCut(ctx context.Context, comments []model.Comment, at func(index int) string, trees bool) (map[string]bool, error) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(comments) == 0 {
		return nil, nil
	}
	emptied, anchored, unpinned := commentCutIDs(comments)
	var undated map[string]bool
	if len(anchored) > 0 {
		var err error
		undated, err = s.idsReadAtTheCut(ctx, asof.CommentAnchorsOrphanedNotGivenStatement, anchored, cut)
		if err != nil {
			return nil, fmt.Errorf("read which comments' anchors no record dates at the cut: %w", err)
		}
	}
	var undatedBlocks map[string]bool
	if len(unpinned) > 0 {
		var err error
		if undatedBlocks, err = s.idsReadAtTheCut(ctx, asof.CommentAnchorBlocksNotGivenStatement, unpinned, cut); err != nil {
			return nil, fmt.Errorf("read which comments' anchor blocks no record gives at the cut: %w", err)
		}
	}
	var unknown map[string]bool
	if len(emptied) > 0 {
		var err error
		unknown, err = s.idsReadAtTheCut(ctx, asof.CommentBodiesNotGivenStatement, emptied, cut)
		if err != nil {
			return nil, fmt.Errorf("read which comments have no body at the cut: %w", err)
		}
	}
	applyCommentsAtTheCut(ctx, cut, comments, at, trees, unknown, undated, undatedBlocks)
	return undatedBlocks, nil
}

// queueCommentsAtTheCut queues the absence reads needed by these comments.
// The caller applies the result after the side tables have filled deliveries and reply blocks.
func queueCommentsAtTheCut(ctx context.Context, b *pgx.Batch, comments []model.Comment, at func(int) string, trees bool) func() map[string]bool {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(comments) == 0 {
		return func() map[string]bool { return nil }
	}
	emptied, anchored, unpinned := commentCutIDs(comments)
	var bodies, anchors, blocks map[string]bool
	if len(anchored) != 0 {
		queueIDsAtTheCut(b, asof.CommentAnchorsOrphanedNotGivenStatement, anchored, cut, &anchors)
	}
	if len(unpinned) != 0 {
		queueIDsAtTheCut(b, asof.CommentAnchorBlocksNotGivenStatement, unpinned, cut, &blocks)
	}
	if len(emptied) != 0 {
		queueIDsAtTheCut(b, asof.CommentBodiesNotGivenStatement, emptied, cut, &bodies)
	}
	return func() map[string]bool {
		applyCommentsAtTheCut(ctx, cut, comments, at, trees, bodies, anchors, blocks)
		return blocks
	}
}

func commentCutIDs(comments []model.Comment) (emptied, anchored, unpinned []string) {
	for index := range comments {
		comment := &comments[index]
		if comment.DeletedAt == nil && comment.Body == "" {
			emptied = append(emptied, comment.ID)
		}
		if comment.Anchor != nil && !comment.Anchor.Orphaned {
			anchored = append(anchored, comment.ID)
		}
		if anchorNamesNoBlock(comment.Anchor) {
			unpinned = append(unpinned, comment.ID)
		}
	}
	return emptied, anchored, unpinned
}

func applyCommentsAtTheCut(ctx context.Context, cut asof.Cut, comments []model.Comment, at func(int) string, trees bool, bodies, anchors, blocks map[string]bool) {
	for index := range comments {
		comment := &comments[index]
		place := at(index)
		if bodies[comment.ID] || deletedSinceTheCut(comment.DeletedAt, cut) {
			leaveOut(ctx, place+"/body")
		}
		if anchors[comment.ID] {
			leaveOut(ctx, place+"/anchor/orphaned")
		}
		if blocks[comment.ID] {
			leaveOut(ctx, place+"/anchor/block_id")
		}
		replyBlockAtTheCut(ctx, comment.ReplyBlock, place, trees)
		leaveOutUndatedAttempts(ctx, place, comment.Deliveries, func(attempt model.CommentDelivery) string { return attempt.State }, undatedCommentAttempt)
	}
}

// messagesAtTheCut names what a past-time answer leaves out of each of reads, the thread at the
// place that at(index) names in the answer ("" for an answer that is one thread): of its root
// (/message) and of each reply (/replies/<n>), the body of a message that its author deleted
// after the cut (deletedSinceTheCut), the text of the block that the message replies to, whether
// it is removed and, where the answer carries display trees (trees), the text's tree, which no
// record gives at the cut but of a deleted message (replyBlocksAtTheCut), and the members of each
// delivery attempt that no event at the cut dates (undatedMessageAttempt). The records give the
// body of every other message at the cut (asof.CommentBodiesNotGivenStatement says why). A
// request at no cut leaves out nothing.
func messagesAtTheCut(ctx context.Context, reads []messageRead, at func(index int) string, trees bool) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return
	}
	var places []string
	var blocks []*model.ReplyBlock
	visit := func(place string, message model.Message) {
		if deletedSinceTheCut(message.DeletedAt, cut) {
			leaveOut(ctx, place+"/body")
		}
		leaveOutUndatedAttempts(ctx, place, message.Deliveries, func(attempt model.MessageDelivery) string { return attempt.State }, undatedMessageAttempt)
		places, blocks = append(places, place), append(blocks, message.ReplyBlock)
	}
	for index, read := range reads {
		thread := at(index)
		visit(thread+"/message", read.Message.Message)
		replyAt := elementsOf(thread + "/replies")
		for reply, shaped := range read.Replies {
			visit(replyAt(reply), shaped.Message)
		}
	}
	replyBlocksAtTheCut(ctx, blocks, func(index int) string { return places[index] }, trees)
}

// replyBlocksAtTheCut names, of each post whose reply block is blocks[index] (nil for a post that
// replies to no block) at the place at(index), the block's text, whether it is removed and, where
// the answer carries display trees (trees), the tree of its text (newReplyBlockRead). No record
// gives a block of a comment or of a message at the cut, whether or not an event of the post
// follows the cut: the block index keeps no state of the blocks with its time, and the
// block-index reconciliation rewrites them with no event, dating what it writes from the post's
// own last edit (refs.IndexOwedItemBlocks), so a re-index after the cut of a post that no event
// changed after it reads as written before the cut. Nor does any record give a part of an ask
// (reason P, leaveOutAskParts). The tree is read from the text the index holds now, so it goes
// out with the text. The block of a post deleted at any time reads removed with no text, as the
// post reads deleted at the cut (decision 14), and nothing of it is left out. The block's node,
// id and reference are the reply's own, which no write changes, and its post's edit time and
// delete mark are the shadow's.
func replyBlocksAtTheCut(ctx context.Context, blocks []*model.ReplyBlock, at func(index int) string, trees bool) {
	for index, block := range blocks {
		replyBlockAtTheCut(ctx, block, at(index), trees)
	}
}

func replyBlockAtTheCut(ctx context.Context, block *model.ReplyBlock, place string, trees bool) {
	if block == nil || block.DeletedAt != nil {
		return
	}
	place += "/reply_block"
	leaveOut(ctx, place+"/text", place+"/removed")
	if trees {
		leaveOut(ctx, place+"/text_tree")
	}
}

// anchorAtTheCut reports whether ctx carries a cut, at which the single read of a comment or an
// ask (getComment, getAsk) reads no document for its anchor's block. There it leaves out the
// place of the block at place/anchor_block (reason E) where the anchor names a block, and where
// blockUnknown says that no record gives the anchor's block id at the cut (commentsAtTheCut,
// askFieldsAtTheCut): then whether the anchor named a block at the cut is unknown. The block
// path is computed from a document tree (pmdoc.BlockPathOf), and a stored version is markdown,
// which holds the id of a typed block only: the tree of the version at the cut does not hold the
// id of an untyped block, nor of the blocks that hold a typed one, so no record gives the path at
// the cut. Where the anchor at the cut names no block and its block id is known, the read gives
// no place. At no cut it leaves out nothing, and the caller reads the place from the live
// document.
func anchorAtTheCut(ctx context.Context, anchor *model.Anchor, place string, blockUnknown bool) bool {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return false
	}
	if blockUnknown || anchor != nil && !anchorNamesNoBlock(anchor) {
		leaveOut(ctx, place+"/anchor_block")
	}
	return true
}

// anchorNamesNoBlock reports whether anchor is an anchor whose block id is missing, null or empty:
// at a cut, an anchor whose block id the backfill of anchor blocks may have written with no event
// (asof.CommentAnchorBlocksNotGivenStatement). Only for such an anchor is that statement sent.
func anchorNamesNoBlock(anchor *model.Anchor) bool {
	return anchor != nil && (anchor.BlockID == nil || *anchor.BlockID == "")
}
