package api

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSweepEndsOnlyThisBuildsCommentAttempts(t *testing.T) {
	t.Parallel()
	const target = "session:s-beta"
	for _, row := range []struct {
		name, cause string
		owe         func(t *testing.T, rig *inventoryRig, post string)
		sweep       func(*server, context.Context) error
	}{
		{"whose mention is gone", undeliverableMentionGone, func(t *testing.T, rig *inventoryRig, post string) {
			execRows(t, rig.database, 1, `delete from comment_mentions where comment_id = $1 and target = $2`, post, target)
		}, (*server).settleUndeliverable},
		{"that a later attempt superseded", mentionSupersededError, func(t *testing.T, rig *inventoryRig, post string) {
			settleAttempt(t, rig.database, post, target, release1Attempt(t, rig.database, post, target), "sent", "s-beta")
		}, (*server).settleSupersededMentions},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
			moved := movedMessages(t, rig, "session:s-alpha", target)
			own, byMessage, byRelease1 := movedReply(t, rig, moved[0], "steer", target), movedReply(t, rig, moved[0], "steer", target), moved[1]
			failFirstAttempts(t, rig, byMessage, 1)
			if attempt := pressRetry(t, rig, messagePath, byMessage, "steer"); attempt != 2 {
				t.Fatalf("the message Retry answered attempt %d, want 2", attempt)
			}
			if attempt := release1CommentRetry(t, rig, byRelease1, target, "issue:"+rig.issue, false); attempt != 2 {
				t.Fatalf("release 1's Retry has the number %d, want 2", attempt)
			}
			for _, owed := range []struct {
				post    string
				attempt int
			}{{own, 1}, {byMessage, 2}, {byRelease1, 2}} {
				row.owe(t, rig, owed.post)
				lapseAttempt(t, rig.database, owed.post, target, owed.attempt)
			}

			left, reads := []string{byMessage, byRelease1}, slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
			before := storetest.LaterReleaseRows(t, rig.database, left, reads...)
			if err := row.sweep(rig.served, testwait.Context(t)); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if got, want := readText(t, rig.database, `
				select concat_ws(': ', state, error) from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
			`, own, target), "failed: "+row.cause; got != want {
				t.Errorf("after the sweep this build's own attempt reads %q, want %q", got, want)
			}
			if after := storetest.LaterReleaseRows(t, rig.database, left, reads...); !maps.Equal(after, before) {
				t.Errorf("the sweep changed an attempt that a message intent or release 1 sends:\n%s", storetest.LaterReleaseDiff(before, after))
			}
		})
	}
}
