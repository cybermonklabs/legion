package conversations

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// queueAtTheCut queues what a read at a past time needs beside the side tables. The function that it returns leaves each member that
// no record gives at that time out of items, which are rows in their form for the answer. ids is the order of the first roots rows.
func (rows *commentThreadRows) queueAtTheCut(ctx context.Context, b *pgx.Batch, ids []string, roots int, parts PostParts) func(items []displaymodel.CommentItem) {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return func([]displaymodel.CommentItem) {}
	}
	places := rows.places(ids, roots, parts.At)
	comments := slices.Clone(rows.comments)
	apply := conversationkit.QueueCommentsAtTheCut(ctx, b, comments, func(index int) string { return places[index] }, parts.Trees)
	return func(items []displaymodel.CommentItem) {
		for index, comment := range rows.comments {
			// The attempts of an item stand below their delivery, and apply would name the places of a flat list.
			comment.Deliveries = nil
			comments[index] = comment
		}
		apply()
		for index, item := range items {
			asof.LeaveOut(ctx, places[index]+"/words_revision")
			delivery := asof.ElementsOf(places[index] + "/deliveries")
			for at, sent := range item.Deliveries {
				leaveOutUndatedAttempts(ctx, delivery(at), sent.Attempts)
			}
		}
	}
}

func leaveOutUndatedAttempts(ctx context.Context, delivery string, attempts []displaymodel.AttemptItem) {
	place := asof.ElementsOf(delivery + "/attempts")
	for index, attempt := range attempts {
		if attempt.State != "" {
			continue
		}
		for _, member := range asof.UndatedAttemptItem() {
			asof.LeaveOut(ctx, place(index)+"/"+member)
		}
	}
}

// places is the place of each of rows in the answer, which has the posts in the order of ids and each reply below its post.
func (rows *commentThreadRows) places(ids []string, roots int, at func(index int) string) []string {
	held := make(map[string]int, roots)
	for index, comment := range rows.comments[:roots] {
		held[comment.ID] = index
	}
	places, answered := make([]string, roots, len(rows.comments)), 0
	for _, id := range ids {
		if index, found := held[id]; found {
			places[index] = at(answered)
			answered++
		}
	}
	for index, count := range rows.replies {
		reply := asof.ElementsOf(places[index] + "/replies")
		for below := range count {
			places = append(places, reply(below))
		}
	}
	return places
}
