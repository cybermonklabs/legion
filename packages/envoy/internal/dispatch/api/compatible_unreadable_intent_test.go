package api

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func leaveUnreadable(t *testing.T, rig *inventoryRig, post string) {
	t.Helper()
	execRows(t, rig.database, 1, `update comments set author = '{"kind": 5}' where id = $1`, post)
}

func pastBoundIntent(t *testing.T, rig *inventoryRig, post, kind string) model.DeliveryIntent {
	t.Helper()
	intents, err := readDeliveryIntents(testwait.Context(t), rig.database.Pool,
		`post_id = $1 and post_kind = $2 and state = 'pending'`, post, kind)
	if err != nil || len(intents) != 1 {
		t.Fatalf("read the pending %s intent of %s: %d rows, %v", kind, post, len(intents), err)
	}
	intents[0].PastBound = true
	return intents[0]
}

func relayPastBound(t *testing.T, rig *inventoryRig, post, kind string) model.IntentOutcome {
	t.Helper()
	outcome, err := rig.served.background().RelayIntent(testwait.Context(t), pastBoundIntent(t, rig, post, kind), nil, model.Fence{})
	if err != nil {
		t.Errorf("relay the %s intent of %s past its bound: %v", kind, post, err)
	}
	return outcome
}

func requireLeftPastBound(t *testing.T, rig *inventoryRig, post, what string) {
	t.Helper()
	reads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	before := storetest.LaterReleaseRows(t, rig.database, []string{post}, reads...)
	if outcome := relayPastBound(t, rig, post, model.IntentPostComment); outcome.Settled {
		t.Errorf("the relay settled %s as %+v, want it left", what, outcome)
	}
	if after := storetest.LaterReleaseRows(t, rig.database, []string{post}, reads...); !maps.Equal(after, before) {
		t.Errorf("the relay changed the rows of %s:\n%s", what, storetest.LaterReleaseDiff(before, after))
	}
}

func requireFailedPastBound(t *testing.T, rig *inventoryRig, post, kind string) {
	t.Helper()
	if outcome := relayPastBound(t, rig, post, kind); !outcome.Settled || outcome.State != model.IntentFailed {
		t.Errorf("the %s intent of %s answered %+v, want it settled failed", kind, post, outcome)
	}
}

// Rows that no build can decode hide who sends an attempt from the relay's own read of it. Past the
// bound, the relay still ends only an attempt that its intent sends.
func TestAnUnreadableIntentPastItsBoundEndsOnlyItsOwnAttempt(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	posts := movedMessages(t, rig, "session:s-alpha", "session:s-alpha", "session:s-alpha")

	t.Run("release 1's Retry at the target of a moved message", func(t *testing.T) {
		post := posts[0]
		release1CommentRetry(t, rig, post, "session:s-alpha", "issue:"+rig.issue, false)
		leaveUnreadable(t, rig, post)
		requireLeftPastBound(t, rig, post, "release 1's Retry")
	})

	t.Run("a pair that the message intent sends", func(t *testing.T) {
		const target = "session:s-beta"
		post := movedReply(t, rig, posts[1], "steer", target)
		lapseAttempt(t, rig.database, post, target, 1)
		if attempt := pressRetry(t, rig, "messages", post, "steer"); attempt != 1 {
			t.Fatalf("the message Retry took attempt %d, want the lapsed attempt 1", attempt)
		}
		lapseAttempt(t, rig.database, post, target, 1)
		leaveUnreadable(t, rig, post)
		requireLeftPastBound(t, rig, post, "the pair's comment intent")

		requireFailedPastBound(t, rig, post, model.IntentPostMessage)
		failure := readText(t, rig.database, `
			select coalesce(last_error, '') from delivery_intents where post_id = $1 and post_kind = 'message'
		`, post)
		if !strings.Contains(failure, "cannot unmarshal number") {
			t.Errorf("the message intent ended with %q, want the decode error", failure)
		}
		ended := target + "/1=1 steer failed: " + failure
		requireMovedAttempts(t, "after the message intent", rig.database, post, ended)

		requireFailedPastBound(t, rig, post, model.IntentPostComment)
		requireMovedAttempts(t, "after the comment intent", rig.database, post, ended)
		if got := readText(t, rig.database, `
			select coalesce(last_error, '') from delivery_intents where post_id = $1 and post_kind = 'comment'
		`, post); got != failure {
			t.Errorf("the comment intent ended with %q, want its attempt's %q", got, failure)
		}
		if receipts := receiptTypes(t, rig.database, post); len(receipts) != 0 {
			t.Errorf("the pair appended the receipts %q, want none", receipts)
		}
	})

	t.Run("a number that is another target's attempt", func(t *testing.T) {
		post := posts[2]
		addMentions(t, rig, post, "s-beta")
		lapseAttempt(t, rig.database, post, "session:s-beta", 1)
		execRows(t, rig.database, 1, `
			insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
			                              reason, delivery, connected_only, dedupe_id)
			select post_kind, post_id, target, 2, event_id, event_owner, event_seq, addressee,
			       reason, delivery, connected_only, dedupe_id
			from delivery_intents where post_id = $1 and post_kind = 'message' and attempt = 1
		`, post)
		leaveUnreadable(t, rig, post)
		requireFailedPastBound(t, rig, post, model.IntentPostMessage)
		requireMovedAttempts(t, "after the message intent", rig.database, post,
			"session:s-alpha/1=1 steer sent", "session:s-beta/1=2 steer pending")
	})
}

func TestAnUnreadableIntentsEndEntersBeforeItTouchesTheAttempt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := enterPostAttemptRig(t, storetest.Open(t))
	post := enterPostAttemptComment(t, rig, "session:s-alpha")
	leaveUnreadable(t, rig, post)
	intent := pastBoundIntent(t, rig, post, model.IntentPostComment)
	deps := rig.served.deps
	callStore, pid := oneConnectionStoreOn(t, deps.Store.Pool.Config())
	deps.Store = callStore
	relay := relayOf(deps)

	arming, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the arming transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = arming.Rollback(context.Background()) })
	if _, err := arming.Exec(ctx, `select pg_advisory_xact_lock(x'41524D44'::int, 0)`); err != nil {
		t.Fatalf("hold the arm's key: %v", err)
	}
	type answer struct {
		outcome model.IntentOutcome
		err     error
	}
	relayed := make(chan answer, 1)
	go func() {
		outcome, err := relay(ctx, intent, nil, model.Fence{})
		relayed <- answer{outcome: outcome, err: err}
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, arming, pid, relayed); answered {
		t.Fatalf("the relay answered %+v without waiting for the arm's key", early)
	}
	var touched []string
	if err := arming.QueryRow(ctx, `
		select coalesce(array_agg(relation::regclass::text || ' ' || mode), '{}') from pg_locks
		where pid = $1 and locktype = 'relation' and mode <> 'AccessShareLock'
		  and relation = any(array['messages', 'message_deliveries', 'comments', 'comment_mentions', 'comment_deliveries']::regclass[])
	`, pid).Scan(&touched); err != nil {
		t.Fatalf("read the locks of backend %d: %v", pid, err)
	}
	if len(touched) != 0 {
		t.Errorf("the relay entered after it locked or wrote %v, want no post, mention or attempt row touched first", touched)
	}
	if err := arming.Rollback(ctx); err != nil {
		t.Fatalf("release the arm's key: %v", err)
	}
	if ended := testwait.Receive(t, "the relay once the key is free", relayed); ended.err != nil || !ended.outcome.Settled {
		t.Errorf("once the key was free the relay answered %+v, want the intent settled", ended)
	}
}
