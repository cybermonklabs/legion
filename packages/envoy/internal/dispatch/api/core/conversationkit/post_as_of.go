package conversationkit

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	undatedCommentAttempt = asof.UndatedCommentAttempt()
)

const requiredByThePostTypes = "packages/envoy-client and the web app read a post of the present as a Comment or a Message of packages/contracts, whose type requires this member."

// CommentFieldsV2 are the members that an /api/v2 answer leaves out of the comment at prefix at a past time.
func CommentFieldsV2(prefix string) []asof.AbsentField {
	return StillRequiredPostFields(prefix, asof.CommentFields(prefix), "body", "reply_block/text", "reply_block/removed",
		"anchor/orphaned", "anchor/block_id", "deliveries/*/state", "deliveries/*/reply_id", "deliveries/*/envelope_id",
		"deliveries/*/resolve_error", "deliveries/*/created_at", "deliveries/*/delivery", "deliveries/*/session_id")
}

// StillRequiredPostFields are fields, with the members below prefix still required in the API document.
func StillRequiredPostFields(prefix string, fields []asof.AbsentField, members ...string) []asof.AbsentField {
	pointers := make([]string, len(members))
	for index, member := range members {
		pointers[index] = prefix + "/" + member
	}
	return asof.StillRequiring(requiredByThePostTypes, fields, pointers...)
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
		asof.LeaveOut(ctx, named...)
	}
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
		undated, err = asof.IDsAt(ctx, s.Deps.Store.Pool, asof.CommentAnchorsOrphanedNotGivenStatement, anchored, cut)
		if err != nil {
			return nil, fmt.Errorf("read which comments' anchors no record dates at the cut: %w", err)
		}
	}
	var undatedBlocks map[string]bool
	if len(unpinned) > 0 {
		var err error
		if undatedBlocks, err = asof.IDsAt(ctx, s.Deps.Store.Pool, asof.CommentAnchorBlocksNotGivenStatement, unpinned, cut); err != nil {
			return nil, fmt.Errorf("read which comments' anchor blocks no record gives at the cut: %w", err)
		}
	}
	var unknown map[string]bool
	if len(emptied) > 0 {
		var err error
		unknown, err = asof.IDsAt(ctx, s.Deps.Store.Pool, asof.CommentBodiesNotGivenStatement, emptied, cut)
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
	asof.QueueIDsAt(b, asof.CommentAnchorsOrphanedNotGivenStatement, anchored, cut, &anchors)
	asof.QueueIDsAt(b, asof.CommentAnchorBlocksNotGivenStatement, unpinned, cut, &blocks)
	asof.QueueIDsAt(b, asof.CommentBodiesNotGivenStatement, emptied, cut, &bodies)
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
		if comment.Anchor.NamesNoBlock() {
			unpinned = append(unpinned, comment.ID)
		}
	}
	return emptied, anchored, unpinned
}

func applyCommentsAtTheCut(ctx context.Context, cut asof.Cut, comments []model.Comment, at func(int) string, trees bool, bodies, anchors, blocks map[string]bool) {
	for index := range comments {
		comment := &comments[index]
		place := at(index)
		if bodies[comment.ID] || core.DeletedSinceTheCut(comment.DeletedAt, cut) {
			asof.LeaveOut(ctx, place+"/body")
		}
		if anchors[comment.ID] {
			asof.LeaveOut(ctx, place+"/anchor/orphaned")
		}
		if blocks[comment.ID] {
			asof.LeaveOut(ctx, place+"/anchor/block_id")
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
	asof.LeaveOut(ctx, place+"/text", place+"/removed")
	if trees {
		asof.LeaveOut(ctx, place+"/text_tree")
	}
}
