// The helpers of row 35 of the release-one rows (TestAKeptRoleCopysEndIsSettledByReleaseOne, in
// twobuild_release_one_moved_test.go), c-rollout's step 17's expiry legs: the kept-role expiry
// skip spec v37's guard gives the base, which release 1 replaces with a settle pass and a prune of
// its own, run with the base as the earlier build and this tree as the later one. A failure of the
// base's side names the skip that the base build RELEASE_ONE_BASE_COMMIT pins lacks. Step 17's leg
// (v), beside that row, ends its pair's kept copy with them too. It carries no build tag, so both
// inners hold it.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The skip of spec v37's guard ("Attempts that a base sender must leave alone") that a failure of
// the base's side of the row names.
const releaseOneLacksKeptExpirySkip = "the base build RELEASE_ONE_BASE_COMMIT pins lacks the guard's kept-role expiry skip of spec v37"

// releaseOneAttemptOf is attempt of post to target as the comment side holds it.
func releaseOneAttemptOf(t *testing.T, database *store.Store, post, target string, attempt int) releaseOneAttempt {
	t.Helper()
	attempts := releaseOneAttempts(t, database, post)
	for _, one := range attempts {
		if one.Target == target && one.Attempt == attempt {
			return one
		}
	}
	t.Fatalf("%s has no attempt %d to %s: %+v", post, attempt, target, attempts)
	return releaseOneAttempt{}
}

// releaseOneAnsweredAttempt is the attempt a comment Retry's answer names.
func releaseOneAnsweredAttempt(t *testing.T, answer httpAnswer) int {
	t.Helper()
	var read struct {
		Attempt int `json:"attempt"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.Attempt == 0 {
		t.Fatalf("the Retry's answer names no attempt: %v: %s", err, answer)
	}
	return read.Attempt
}

// releaseOneKeptCopy is the copy the listener kept, for role's next holder, of a build's publish of
// attempt of post: the envelope the attempt records, and the publish's key.
type releaseOneKeptCopy struct {
	post     listenerwire.DispatchPost
	role     string
	attempt  int
	envelope string
	key      string
}

// awaitReleaseOneKeptCopy waits until sender's build published attempt of post to role, the listener
// kept it for the role's next holder, and the attempt reads queued under the kept copy's envelope,
// and answers the copy, keyed as that build's latest kept publish of post by then: an earlier
// attempt's publish may be under another key. kind is the post's kind as that build's publish
// names it.
func awaitReleaseOneKeptCopy(t *testing.T, roll *releaseOneRoll, sender, kind, post, role string, attempt int) releaseOneKeptCopy {
	t.Helper()
	kept := func() []releaseOneSend {
		var kept []releaseOneSend
		for _, send := range roll.listener.sendsOf(post, sender) {
			if send.kept {
				kept = append(kept, send)
			}
		}
		return kept
	}
	testwait.Until(t, fmt.Sprintf("the %s build's publish of %s to role %s to be kept for its next holder", sender, post, role), func() ([]releaseOneSend, bool) {
		sends := kept()
		return sends, len(sends) > 0
	})
	envelope := testwait.Until(t, fmt.Sprintf("attempt %d of %s to role %s to read queued under its kept copy's envelope", attempt, post, role), func() (string, bool) {
		var envelope string
		releaseOneScan(t, roll.database, "read the envelope of attempt "+fmt.Sprint(attempt)+" of "+post, `
			select coalesce((select envelope_id from comment_deliveries
			                 where comment_id = $1::uuid and target = $2 and attempt = $3 and state = 'queued'), '')`,
			[]any{post, "role:" + role, attempt}, &envelope)
		return envelope, envelope != ""
	})
	sends := kept()
	return releaseOneKeptCopy{post: listenerwire.DispatchPost{Kind: kind, ID: post}, role: role, attempt: attempt, envelope: envelope, key: sends[len(sends)-1].key}
}

// endReleaseOneKeptCopy ends kept as a listener's walk ends a copy no session took: it stores the
// copy on its role's kept lane, as the listener's publish route keeps one for the role's first
// holder (bus.KeptCopyDispatchDelivery), then the copy's expiry notice (bus.KeptCopyExpiry), and
// answers the notice's stream sequence. The listener stand-in keeps no copy on the lane, and an
// outbox records a notice only once it has read the copy it names back from the lane
// (noticedCopy in internal/dispatch/outbox).
func endReleaseOneKeptCopy(t *testing.T, roll *releaseOneRoll, kept releaseOneKeptCopy, forwardUnconfirmed bool) uint64 {
	t.Helper()
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "Kept for the role's next holder."},
		contracts.RoleTopicPrefix+kept.role, bus.PublishDedupePrefix+kept.key)
	item.EventID, item.SourceEventID = kept.envelope, bus.DispatchPostEventID(kept.post)
	sequence := storeReleaseOneOnStream(t, roll, bus.KeptRoleSubject(kept.role), bus.KeptMsgID(item.DedupeKey, kept.role), item)
	now := time.Now()
	return storeReleaseOneOnStream(t, roll, bus.KeptExpiredSubject(kept.role), bus.KeptExpiryMsgID(kept.role, sequence), bus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: kept.role, Attempt: 1, DedupeKey: item.DedupeKey,
		Sequence: sequence, KeptAt: now.Add(-time.Hour).UnixMilli(), DroppedAt: now.UnixMilli(), ForwardUnconfirmed: forwardUnconfirmed,
	})
}

// storeReleaseOneOnStream stores value, as JSON, on subject of the roll's stream under msgID, and
// answers its stream sequence.
func storeReleaseOneOnStream(t *testing.T, roll *releaseOneRoll, subject, msgID string, value any) uint64 {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := roll.js.Publish(subject, data, natsgo.MsgId(msgID), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store %s on %s: %v", msgID, subject, err)
	}
	return ack.Sequence
}

// releaseOneKeptExpiryCursor is the stream sequence of the last expiry notice an outbox read past,
// 0 before any.
func releaseOneKeptExpiryCursor(t *testing.T, database *store.Store) uint64 {
	t.Helper()
	return uint64(releaseOneCount(t, database, "read the expiry notices' cursor",
		`select coalesce((select sequence from outbox_kept_expiry_cursor), 0)`))
}

// releaseOneKeptRecords is the post kinds of the records kept_delivery_expiries holds of the end
// of kept.
func releaseOneKeptRecords(t *testing.T, database *store.Store, kept releaseOneKeptCopy) []string {
	t.Helper()
	return releaseOneStrings(t, database, "read the records of the end of "+kept.post.ID+"'s kept copy", `
		select post_kind from kept_delivery_expiries where envelope_id = $1 and role = $2 and post_id = $3::uuid order by post_kind`,
		kept.envelope, kept.role, kept.post.ID)
}

// releaseOneFailedReceipts is the error of each comment.delivery receipt that reports attempt of
// post to target failed.
func releaseOneFailedReceipts(t *testing.T, database *store.Store, post, target string, attempt int) []string {
	t.Helper()
	return releaseOneStrings(t, database, "read the failed receipts of attempt "+fmt.Sprint(attempt)+" of "+post, `
		select coalesce(payload->>'error', '') from events
		where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'target' = $2
		  and (payload->>'attempt')::int = $3 and payload->>'state' = 'failed'
		order by id`, post, target, attempt)
}

// holdReleaseOneOwnerLock takes issue's owner lock on a transaction of the test's own, as a writer
// of the issue holds it, and answers that transaction's backend and the function that lets the
// lock go.
func holdReleaseOneOwnerLock(t *testing.T, database *store.Store, issue string) (pid int, letGo func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	letGo = func() { _ = holder.Rollback(ctx) }
	t.Cleanup(letGo)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", issue, err)
	}
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend that holds the owner lock of %s: %v", issue, err)
	}
	return pid, letGo
}
