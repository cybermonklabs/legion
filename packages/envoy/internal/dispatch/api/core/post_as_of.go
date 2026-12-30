package core

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	undatedCommentAttempt = asof.UndatedCommentAttempt()
)

func ElementsOf(prefix string) func(index int) string {
	return func(index int) string { return prefix + "/" + strconv.Itoa(index) }
}

func DeletedSinceTheCut(deletedAt *time.Time, cut asof.Cut) bool {
	return deletedAt != nil && deletedAt.After(cut.Time())
}

func LeaveOutUndatedAttempts[Attempt any](ctx context.Context, place string, attempts []Attempt, state func(Attempt) string, members []string) {
	for index, attempt := range attempts {
		if state(attempt) != "" {
			continue
		}
		at := place + "/deliveries/" + strconv.Itoa(index) + "/"
		named := make([]string, len(members))
		for member := range members {
			named[member] = at + members[member]
		}
		LeaveOut(ctx, named...)
	}
}

func (s *Server) IdsReadAtTheCut(ctx context.Context, statement string, ids []string, cut asof.Cut) (map[string]bool, error) {
	return idsReadAtTheCutOn(ctx, s.Deps.Store.Pool, statement, ids, cut)
}

func idsReadAtTheCutOn(ctx context.Context, q store.Queryer, statement string, ids []string, cut asof.Cut) (map[string]bool, error) {
	rows, err := q.Query(ctx, statement, ids, cut.Time())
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

func (s *Server) CommentsAtTheCut(ctx context.Context, comments []model.Comment, at func(index int) string, trees bool) (map[string]bool, error) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(comments) == 0 {
		return nil, nil
	}
	emptied, anchored, unpinned := commentCutIDs(comments)
	var undated map[string]bool
	if len(anchored) > 0 {
		var err error
		undated, err = s.IdsReadAtTheCut(ctx, asof.CommentAnchorsOrphanedNotGivenStatement, anchored, cut)
		if err != nil {
			return nil, fmt.Errorf("read which comments' anchors no record dates at the cut: %w", err)
		}
	}
	var undatedBlocks map[string]bool
	if len(unpinned) > 0 {
		var err error
		if undatedBlocks, err = s.IdsReadAtTheCut(ctx, asof.CommentAnchorBlocksNotGivenStatement, unpinned, cut); err != nil {
			return nil, fmt.Errorf("read which comments' anchor blocks no record gives at the cut: %w", err)
		}
	}
	var unknown map[string]bool
	if len(emptied) > 0 {
		var err error
		unknown, err = s.IdsReadAtTheCut(ctx, asof.CommentBodiesNotGivenStatement, emptied, cut)
		if err != nil {
			return nil, fmt.Errorf("read which comments have no body at the cut: %w", err)
		}
	}
	applyCommentsAtTheCut(ctx, cut, comments, at, trees, unknown, undated, undatedBlocks)
	return undatedBlocks, nil
}

func QueueCommentsAtTheCut(ctx context.Context, b *pgx.Batch, comments []model.Comment, at func(int) string, trees bool) func() map[string]bool {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return func() map[string]bool { return nil }
	}
	emptied, anchored, unpinned := commentCutIDs(comments)
	var bodies, anchors, blocks map[string]bool
	queueIDsAtTheCut(b, asof.CommentAnchorsOrphanedNotGivenStatement, anchored, cut, &anchors)
	queueIDsAtTheCut(b, asof.CommentAnchorBlocksNotGivenStatement, unpinned, cut, &blocks)
	queueIDsAtTheCut(b, asof.CommentBodiesNotGivenStatement, emptied, cut, &bodies)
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
		if bodies[comment.ID] || DeletedSinceTheCut(comment.DeletedAt, cut) {
			LeaveOut(ctx, place+"/body")
		}
		if anchors[comment.ID] {
			LeaveOut(ctx, place+"/anchor/orphaned")
		}
		if blocks[comment.ID] {
			LeaveOut(ctx, place+"/anchor/block_id")
		}
		ReplyBlockAtTheCut(ctx, comment.ReplyBlock, place, trees)
		LeaveOutUndatedAttempts(ctx, place, comment.Deliveries, func(attempt model.CommentDelivery) string { return attempt.State }, undatedCommentAttempt)
	}
}

func ReplyBlockAtTheCut(ctx context.Context, block *model.ReplyBlock, place string, trees bool) {
	if block == nil || block.DeletedAt != nil {
		return
	}
	place += "/reply_block"
	LeaveOut(ctx, place+"/text", place+"/removed")
	if trees {
		LeaveOut(ctx, place+"/text_tree")
	}
}

func AnchorAtTheCut(ctx context.Context, anchor *model.Anchor, place string, blockUnknown bool) bool {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return false
	}
	if blockUnknown || anchor != nil && !anchorNamesNoBlock(anchor) {
		LeaveOut(ctx, place+"/anchor_block")
	}
	return true
}

func anchorNamesNoBlock(anchor *model.Anchor) bool {
	return anchor != nil && (anchor.BlockID == nil || *anchor.BlockID == "")
}
