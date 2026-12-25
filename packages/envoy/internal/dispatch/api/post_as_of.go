package api

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	undatedCommentAttempt = asof.UndatedCommentAttempt()
	undatedMessageAttempt = asof.UndatedMessageAttempt()
)

func elementsOf(prefix string) func(index int) string {
	return func(index int) string { return prefix + "/" + strconv.Itoa(index) }
}

func deletedSinceTheCut(deletedAt *time.Time, cut asof.Cut) bool {
	return deletedAt != nil && deletedAt.After(cut.Time())
}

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

func (s *server) idsReadAtTheCut(ctx context.Context, statement string, ids []string, cut asof.Cut) (map[string]bool, error) {
	return idsReadAtTheCutOn(ctx, s.deps.Store.Pool, statement, ids, cut)
}

// idsReadAtTheCutOn is idsReadAtTheCut read on q, such as a search's reads under its deadline.
func idsReadAtTheCutOn(ctx context.Context, q store.Queryer, statement string, ids []string, cut asof.Cut) (map[string]bool, error) {
	rows, err := q.Query(ctx, statement, ids, cut.Time())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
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

func (s *server) commentsAtTheCut(ctx context.Context, comments []model.Comment, at func(index int) string, trees bool) (map[string]bool, error) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(comments) == 0 {
		return nil, nil
	}
	var emptied, anchored, unpinned []string
	blocks := make([]*model.ReplyBlock, len(comments))
	for index, comment := range comments {
		place := at(index)
		switch {
		case deletedSinceTheCut(comment.DeletedAt, cut):
			leaveOut(ctx, place+"/body")
		case comment.DeletedAt == nil && comment.Body == "":
			emptied = append(emptied, comment.ID)
		}
		if comment.Anchor != nil && !comment.Anchor.Orphaned {
			anchored = append(anchored, comment.ID)
		}
		if anchorNamesNoBlock(comment.Anchor) {
			unpinned = append(unpinned, comment.ID)
		}
		blocks[index] = comment.ReplyBlock
		leaveOutUndatedAttempts(ctx, place, comment.Deliveries, func(attempt model.CommentDelivery) string { return attempt.State }, undatedCommentAttempt)
	}
	replyBlocksAtTheCut(ctx, blocks, at, trees)
	if len(anchored) > 0 {
		undated, err := s.idsReadAtTheCut(ctx, asof.CommentAnchorsOrphanedNotGivenStatement, anchored, cut)
		if err != nil {
			return nil, fmt.Errorf("read which comments' anchors no record dates at the cut: %w", err)
		}
		for index, comment := range comments {
			if undated[comment.ID] {
				leaveOut(ctx, at(index)+"/anchor/orphaned")
			}
		}
	}
	var undatedBlocks map[string]bool
	if len(unpinned) > 0 {
		var err error
		if undatedBlocks, err = s.idsReadAtTheCut(ctx, asof.CommentAnchorBlocksNotGivenStatement, unpinned, cut); err != nil {
			return nil, fmt.Errorf("read which comments' anchor blocks no record gives at the cut: %w", err)
		}
		for index, comment := range comments {
			if undatedBlocks[comment.ID] {
				leaveOut(ctx, at(index)+"/anchor/block_id")
			}
		}
	}
	if len(emptied) == 0 {
		return undatedBlocks, nil
	}
	unknown, err := s.idsReadAtTheCut(ctx, asof.CommentBodiesNotGivenStatement, emptied, cut)
	if err != nil {
		return nil, fmt.Errorf("read which comments have no body at the cut: %w", err)
	}
	for index, comment := range comments {
		if unknown[comment.ID] {
			leaveOut(ctx, at(index)+"/body")
		}
	}
	return undatedBlocks, nil
}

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

func replyBlocksAtTheCut(ctx context.Context, blocks []*model.ReplyBlock, at func(index int) string, trees bool) {
	for index, block := range blocks {
		if block == nil || block.DeletedAt != nil {
			continue
		}
		place := at(index) + "/reply_block"
		leaveOut(ctx, place+"/text", place+"/removed")
		if trees {
			leaveOut(ctx, place+"/text_tree")
		}
	}
}

func anchorAtTheCut(ctx context.Context, anchor *model.Anchor, place string, blockUnknown bool) bool {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return false
	}
	if blockUnknown || anchor != nil && !anchorNamesNoBlock(anchor) {
		leaveOut(ctx, place+"/anchor_block")
	}
	return true
}

func anchorNamesNoBlock(anchor *model.Anchor) bool {
	return anchor != nil && (anchor.BlockID == nil || *anchor.BlockID == "")
}
