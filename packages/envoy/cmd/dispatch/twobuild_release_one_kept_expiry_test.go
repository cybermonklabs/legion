//go:build twobuild_release_one

// Row 35 of the release-one rows (twobuild_release_one_test.go), c-rollout's step 17's expiry legs:
// the kept-role expiry skip spec v37's guard gives the base, which release 1 replaces with a
// settle pass and a prune of its own, run with the base as the earlier build and this tree as the
// later one. A failure of the base's side names the skip that the base build
// RELEASE_ONE_BASE_COMMIT pins lacks.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// and answers the copy; kind is the post's kind as that build's publish names it.
func awaitReleaseOneKeptCopy(t *testing.T, roll *releaseOneRoll, sender, kind, post, role string, attempt int) releaseOneKeptCopy {
	t.Helper()
	send := testwait.Until(t, fmt.Sprintf("the %s build's publish of %s to role %s to be kept for its next holder", sender, post, role), func() (releaseOneSend, bool) {
		for _, send := range roll.listener.sendsOf(post, sender) {
			if send.kept {
				return send, true
			}
		}
		return releaseOneSend{}, false
	})
	envelope := testwait.Until(t, fmt.Sprintf("attempt %d of %s to role %s to read queued under its kept copy's envelope", attempt, post, role), func() (string, bool) {
		var envelope string
		releaseOneScan(t, roll.database, "read the envelope of attempt "+fmt.Sprint(attempt)+" of "+post, `
			select coalesce((select envelope_id from comment_deliveries
			                 where comment_id = $1::uuid and target = $2 and attempt = $3 and state = 'queued'), '')`,
			[]any{post, "role:" + role, attempt}, &envelope)
		return envelope, envelope != ""
	})
	return releaseOneKeptCopy{post: listenerwire.DispatchPost{Kind: kind, ID: post}, role: role, attempt: attempt, envelope: envelope, key: send.key}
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

// TestAKeptRoleCopysEndIsSettledByReleaseOne: a kept role copy ends while a base process holds the
// outbox, for a queued release-1 attempt to that role, a release-1 Retry of a base message carried
// to the role on an issue: the base's kept-role expiry pass takes no owner lock, the test holding
// the issue's, leaves the attempt queued, records the copy's end and moves its cursor past the
// notice; the next release-1 holder of the outbox settles the attempt failed, and its receipt
// keeps the notice's forward_unconfirmed. A base message to the role on no issue and no document is
// one the base publishes and neither keeps nor settles, as main does, its broker appending no event
// of such a message, while a later base post still reaches its session on time; release 1 keeps it
// once the last base process has ended. A release-1 Retry of it fares as the one on an issue, whose
// owner key the base reads none of, except that release 1 settles that attempt failed with no
// receipt, a carried post with no owner having no owner to append one on, so the row reads the
// attempt's own row; and a later notice, of the base's own role message on an issue, is settled
// by the base. With the records of that second copy's end put back past their 73 hours while the
// base holds the outbox, the base's prune deletes the message-kind record and the comment-kind
// record survives; release 1 still settles the attempt, and its prune then deletes the
// comment-kind record.
func TestAKeptRoleCopysEndIsSettledByReleaseOne(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	issue := roll.makeIssue(t, base, "RKE")
	ownIssue, _ := base.createIssueIn(t, roll.project, "Release one RKE, the base's own role message", "# Spec\n\nThe base's own role message.\n")
	role := "r-ke-" + strings.ToLower(uniqueProjectKey(t, "R"))
	target := "role:" + role

	carried := releaseOneIssueMessage(t, base, issue, "A base message to the role, which release 1 retries.", target, nil)
	ownerless := releaseOneRoleMessage(t, roll.database, role, "A base message to the role on no issue, which release 1 retries.", false)
	own := awaitReleaseOneKeptCopy(t, roll, releaseOneBaseSender, listenerwire.DispatchPostMessage,
		releaseOneIssueMessage(t, base, ownIssue, "The base's own message to the role.", target, nil), role, 1)
	awaitReleaseOneKeptCopy(t, roll, releaseOneBaseSender, listenerwire.DispatchPostMessage, carried, role, 1)
	// The base appends no event of a message on no issue to a role ("ownerless event requires
	// session target", events/broker.go at the base pin): its relay publishes the attempt and
	// neither keeps nor settles it.
	testwait.Until(t, "the base's relay to publish the attempt of the role message on no issue", func() ([]releaseOneSend, bool) {
		sends := roll.listener.sendsOf(ownerless, releaseOneBaseSender)
		return sends, len(sends) > 0
	})
	if attempt := releaseOneAttemptOf(t, roll.database, ownerless, target, 1); attempt.State != model.DeliveryStatePending {
		t.Errorf("the base's relay left the attempt of the role message on no issue %+v, want it pending", attempt)
	}
	other := releaseOneSessionID()
	later := releaseOneDirectMessage(t, base, other, "A later base message to another session.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, later, other, releaseOneOnTime, "the base's later message to another session")

	stop(t, base)
	awaitReleaseOnePublisher(t, head, "release 1")
	awaitReleaseOneKeptCopy(t, roll, releaseOneHeadSender, listenerwire.DispatchPostComment, ownerless, role, 1)
	retried := map[string]releaseOneKeptCopy{}
	for _, post := range []string{carried, ownerless} {
		answer := requireReleaseOneStatus(t, "release 1's Retry of "+post+" to the role", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
			map[string]any{"delivery": "steer", "target": target}, asReleaseOnePerson()), http.StatusCreated)
		retried[post] = awaitReleaseOneKeptCopy(t, roll, releaseOneHeadSender, listenerwire.DispatchPostComment, post, role, releaseOneAnsweredAttempt(t, answer))
	}

	base = roll.startBase(t)
	stop(t, head)
	awaitReleaseOnePublisher(t, base, "the base again")
	pid, letGo := holdReleaseOneOwnerLock(t, roll.database, issue)
	first := endReleaseOneKeptCopy(t, roll, retried[carried], true)
	endReleaseOneKeptCopy(t, roll, retried[ownerless], false)
	last := endReleaseOneKeptCopy(t, roll, own, false)
	testwait.Until(t, "the base's kept-role expiry pass to read past the notices of release 1's attempts and of its own role message while the test holds the owner lock of "+
		issue+", taking no owner lock and reading no owner key for them ("+releaseOneLacksKeptExpirySkip+" where it does not)", func() (string, bool) {
		cursor := releaseOneKeptExpiryCursor(t, roll.database)
		if cursor < first && releaseOneCount(t, roll.database, "count the backends queued behind the test's owner lock",
			`select count(*) from pg_stat_activity where $1::int = any(pg_blocking_pids(pid))`, pid) > 0 {
			t.Fatalf("a base backend queued behind the owner lock of %s the test holds before the base's expiry pass read past the notice of release 1's queued attempt of %s (cursor %d, notice %d): %s\nqueued statements: %v\n%s's comment.created events: %d",
				issue, carried, cursor, first, releaseOneLacksKeptExpirySkip,
				releaseOneStrings(t, roll.database, "read the queued statements", `select query from pg_stat_activity where $1::int = any(pg_blocking_pids(pid))`, pid),
				carried, releaseOneCount(t, roll.database, "count the carried post's comment.created events",
					`select count(*) from events where type = 'comment.created' and payload ->> 'id' = $1`, carried))
		}
		return fmt.Sprintf("cursor %d, notices %d to %d", cursor, first, last), cursor >= last
	})
	for _, post := range []string{carried, ownerless} {
		kept := retried[post]
		if attempt := releaseOneAttemptOf(t, roll.database, post, target, kept.attempt); attempt.State != model.DeliveryStateQueued {
			t.Errorf("the base's kept-role expiry pass settled release 1's attempt %d of %s, which reads %s: %s", kept.attempt, post, attempt.State, releaseOneLacksKeptExpirySkip)
		}
		if records := releaseOneKeptRecords(t, roll.database, kept); !slices.Contains(records, listenerwire.DispatchPostComment) {
			t.Errorf("the base's pass kept no record of the end of release 1's copy of %s, whose records are of kinds %v: %s", post, records, releaseOneLacksKeptExpirySkip)
		}
	}
	letGo()
	if settled := releaseOneAttemptOf(t, roll.database, own.post.ID, target, own.attempt); settled.State != model.DeliveryStateFailed ||
		settled.Error == nil || *settled.Error != model.KeptDeliveryExpiredError(false) {
		t.Errorf("the base left its own role message's attempt %+v at its kept copy's end, want it failed with %q", settled, model.KeptDeliveryExpiredError(false))
	}

	aged := retried[ownerless]
	if records := releaseOneKeptRecords(t, roll.database, aged); !slices.Contains(records, listenerwire.DispatchPostMessage) {
		t.Errorf("the record of the end of release 1's copy of %s has no message-kind twin for the base's prune to delete, its records being of kinds %v", ownerless, records)
	}
	releaseOneExec(t, roll.database, "put the records of the end of "+ownerless+"'s copy past their 73 hours", `
		update kept_delivery_expiries set recorded_at = now() - make_interval(secs => $4)
		where envelope_id = $1 and role = $2 and post_id = $3::uuid`, aged.envelope, role, ownerless, (store.KeptDeliveryExpiryRetention + time.Hour).Seconds())
	testwait.Until(t, "the base's prune to delete the message-kind record of the end of "+ownerless+"'s copy past its 73 hours", func() ([]string, bool) {
		records := releaseOneKeptRecords(t, roll.database, aged)
		return records, !slices.Contains(records, listenerwire.DispatchPostMessage)
	})
	if records := releaseOneKeptRecords(t, roll.database, aged); !slices.Contains(records, listenerwire.DispatchPostComment) {
		t.Errorf("the comment-kind record of the end of release 1's copy of %s is gone with the message-kind one past 73 hours: the base pruned it (%s), or the mirror carried the delete to it",
			ownerless, releaseOneLacksKeptExpirySkip)
	}

	head = roll.startHead(t)
	stop(t, base)
	awaitReleaseOnePublisher(t, head, "release 1 after the base")
	for post, forwardUnconfirmed := range map[string]bool{carried: true, ownerless: false} {
		kept := retried[post]
		settled := testwait.Until(t, "release 1 holding the outbox to settle its queued attempt of "+post+" by the base's record of its kept copy's end", func() (releaseOneAttempt, bool) {
			attempt := releaseOneAttemptOf(t, roll.database, post, target, kept.attempt)
			return attempt, attempt.State != model.DeliveryStateQueued
		})
		if want := model.KeptDeliveryExpiredError(forwardUnconfirmed); settled.State != model.DeliveryStateFailed || settled.Error == nil || *settled.Error != want {
			t.Errorf("release 1 settled its attempt of %s as %+v, want it failed with %q", post, settled, want)
		}
	}
	if receipts, want := releaseOneFailedReceipts(t, roll.database, carried, target, retried[carried].attempt), model.KeptDeliveryExpiredError(true); !slices.Equal(receipts, []string{want}) {
		t.Errorf("release 1's settle of its attempt of %s appended failed receipts %q, want one that keeps the notice's forward_unconfirmed, %q", carried, receipts, want)
	}
	if receipts := releaseOneFailedReceipts(t, roll.database, ownerless, target, retried[ownerless].attempt); len(receipts) > 0 {
		t.Errorf("release 1's settle of its attempt of %s, a carried post with no owner, appended failed receipts %q, want none", ownerless, receipts)
	}
	testwait.Until(t, "release 1's prune to delete the comment-kind record of the end of "+ownerless+"'s copy, its attempt settled and the record past its 73 hours", func() ([]string, bool) {
		records := releaseOneKeptRecords(t, roll.database, aged)
		return records, !slices.Contains(records, listenerwire.DispatchPostComment)
	})
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}
