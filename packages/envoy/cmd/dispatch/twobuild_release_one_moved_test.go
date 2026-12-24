//go:build twobuild

// The release-one rows that run inside dispatch_twobuild_same_test, each longer than a release-one
// row's own target allows; dispatch_twobuild_previous_test skips them (its args) to stay inside its
// share of the two-build time. Their roll and helpers are twobuild_release_one_roll_test.go's,
// twobuild_release_one_ownerless_test.go's and twobuild_release_one_harness_test.go's.
package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestACarriedPendingAttemptIsSentOnceUnderItsMessageKeyAfterTheBaseStops(t *testing.T) {
	t.Parallel()
	testCarriedPendingAttemptIsSentOnceUnderItsMessageKey(t, false)
}

// ───── (17) release 1 holds a base message until the base ends ──────────────

// TestReleaseOneHoldsABaseMessageUntilTheBaseEnds: while release 1 holds the publisher and a base
// process serves, release 1 sends neither a direct message the base writes nor a carried pending
// attempt that has no intent; it sends each once after the last base process ends.
func TestReleaseOneHoldsABaseMessageUntilTheBaseEnds(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	// The killed base process of the strand stays live in the registry for its window
	// (processes.LiveWindow), so a base process is live from release 1's first pass on.
	carried := strandReleaseOneCarried(t, roll, "RHB")
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t)
	s := releaseOneSessionID()
	message := releaseOneDirectMessage(t, base, s, "A base direct message release 1 holds while the base serves.", "steer", nil)
	roll.listener.requireNoSend(t, 20*time.Second, "while a base process serves", message, carried.pending)
	stop(t, base)
	requireReleaseOneDeliveredOnce(t, roll, message, s, releaseOneRelayWait, "the base's direct message once the base ended")
	requireReleaseOneDeliveredOnce(t, roll, carried.pending, carried.sessions[0], releaseOneRelayWait, "the carried attempt once the base ended")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the base ended")
	requireReleaseOneKeysOnce(t, roll, message, "the base's direct message")
	requireReleaseOneKeysOnce(t, roll, carried.pending, "the carried attempt")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestABaseMessageRetryOfAMovedPostIsPublishedOnceUnderOneKey: a base message Retry of a carried
// message and of a mirrored reply on an issue each publish once under the message's key, and no
// build publishes either attempt under the mention's key; a release-1 Retry, in the same mode, of a
// base attempt while the base serves is published once, by release 1, under one key; and a base
// message Retry that resumes, in the same mode, a pending attempt release 1 opened leaves it
// published once under one key.
func TestABaseMessageRetryOfAMovedPostIsPublishedOnceUnderOneKey(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	issue := roll.makeIssue(t, base, "RMR")
	s := releaseOneSessionID()
	carried := releaseOneDirectMessage(t, base, s, "A carried message the base retries.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, carried, s, releaseOneOnTime, "the carried message")
	root := releaseOneIssueMessage(t, base, issue, "A moved issue thread for the mirrored reply.", "session:"+s, nil)
	requireReleaseOneDeliveredOnce(t, roll, root, s, releaseOneOnTime, "the moved thread's root")
	reply := releaseOneID(t, "release 1's reply in the moved thread", releaseOneCall(t, head, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A mirrored reply the base retries.", "reply_to": root, "mentions": []map[string]string{{"target": "session:" + s}}},
		asReleaseOnePerson()), http.StatusCreated)
	requireReleaseOneDeliveredOnce(t, roll, reply, s, releaseOneRelayWait, "the mirrored reply")
	for _, post := range []string{carried, reply} {
		count := len(roll.listener.sendsOf(post, ""))
		requireReleaseOneStatus(t, "the base's message Retry of "+post, releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+post+"/deliveries",
			map[string]any{"delivery": "steer"}, asReleaseOnePerson()), http.StatusCreated)
		requireReleaseOneRetryOnce(t, roll, post, count, "", post+":steer", "the base's message Retry")
	}

	taken := releaseOneDirectMessage(t, base, s, "A base attempt release 1 retries.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, taken, s, releaseOneOnTime, "the base attempt")
	resumed := releaseOneDirectMessage(t, base, s, "A pending attempt release 1 opens and the base resumes.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, resumed, s, releaseOneOnTime, "the message whose retry the base resumes")
	// Release 1 relays a carried post's comment-kind intent only as the outbox's holder (its intent
	// pass runs under the publisher's hold), and the guard keeps the base off such an intent: the
	// base hands the publisher to release 1 and serves on beside it.
	stop(t, base)
	awaitReleaseOnePublisher(t, head, "release 1")
	base = roll.startBase(t)
	count := len(roll.listener.sendsOf(taken, ""))
	requireReleaseOneStatus(t, "release 1's Retry of the base attempt", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+taken+"/deliveries",
		map[string]any{"delivery": "steer", "target": "session:" + s}, asReleaseOnePerson()), http.StatusCreated)
	requireReleaseOneRetryOnce(t, roll, taken, count, releaseOneHeadSender, taken+":steer", "release 1's Retry of a base attempt")

	count = len(roll.listener.sendsOf(resumed, ""))
	hold := roll.listener.hold(func(sender, key string) bool { return strings.HasPrefix(key, resumed) })
	requireReleaseOneStatus(t, "release 1's Retry that opens a pending attempt", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+resumed+"/deliveries",
		map[string]any{"delivery": "steer", "target": "session:" + s}, asReleaseOnePerson()), http.StatusCreated)
	requireReleaseOneStatus(t, "the base's message Retry that resumes it", releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+resumed+"/deliveries",
		map[string]any{"delivery": "steer"}, asReleaseOnePerson()), http.StatusCreated)
	hold.Release()
	requireReleaseOneRetryOnce(t, roll, resumed, count, "", resumed+":steer", "the base's Retry of release 1's pending attempt")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (25) release 1 relays a base message intent at 48 hours ──────────────

// TestReleaseOneRelaysABaseMessageIntentAt48HoursWhileTheBaseServes: under a moved relay clock (the
// intent's created_at put 48 hours back, since the rule reads the database's clock), release 1
// relays a base message intent once while a base process is live.
func TestReleaseOneRelaysABaseMessageIntentAt48HoursWhileTheBaseServes(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t)
	s := releaseOneSessionID()
	message := releaseOneDirectMessage(t, base, s, "A base message intent release 1 relays at 48 hours.", "steer", nil)
	roll.listener.requireNoSend(t, 10*time.Second, "before the intent is 48 hours old", message)
	releaseOneExec(t, roll.database, "move the intent 48 hours back", `
		update delivery_intents set created_at = now() - interval '48 hours 1 minute', claimed_at = null
		where post_id = $1::uuid and state = 'pending'`, message)
	// An update notifies nothing, and release 1 reads again only every 15 s (earlierBuildRecheck)
	// whether to leave the intent to the live base: the notice an intent's insert sends wakes its
	// intent pass, as the moved clock's intent would have been read at its insert.
	releaseOneExec(t, roll.database, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
	send := requireReleaseOneDeliveredOnce(t, roll, message, s, releaseOneRelayWait, "the base message intent at 48 hours")
	if send.sender != releaseOneHeadSender {
		t.Errorf("the %s build relayed the 48-hour intent, want release 1", send.sender)
	}
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the 48-hour relay")
	requireReleaseOneKeysOnce(t, roll, message, "the base message intent at 48 hours")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (14) a base reply in a moved thread after a rollback is sent once ────

// TestABaseReplyInAMovedThreadAfterARollbackIsSentOnce: after release 1 has served and stopped, a
// person's reply with a session mention posted from a base tab in a moved issue thread (the base's
// comment route appends its comment.created, so it is no carried post) is sent once by the base's
// comment relay, and the base's message senders leave its message side alone because its
// comment-kind intent names it.
func TestABaseReplyInAMovedThreadAfterARollbackIsSentOnce(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	base := roll.startBase(t)
	issue := roll.makeIssue(t, base, "RRB")
	s := releaseOneSessionID()
	root := releaseOneIssueMessage(t, base, issue, "A moved thread a base tab replies in.", "", nil)
	stop(t, base)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	releaseOneDirectPost(t, head, s, "Release 1 serves before the rollback.", "steer", nil)
	stop(t, head)
	base = roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base after the rollback")
	reply := releaseOneID(t, "the base tab's reply in the moved thread", releaseOneCall(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A base tab's reply in the moved thread.", "reply_to": root, "mentions": []map[string]string{{"target": "session:" + s}}},
		asReleaseOnePerson()), http.StatusCreated)
	requireReleaseOneDeliveredOnce(t, roll, reply, s, releaseOneOnTime, "the base tab's reply")
	awaitReleaseOneClaimsLapsed(t, roll.database, "the base tab's reply", reply)
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the base's sweeps after the reply's claims lapsed")
	requireReleaseOneKeysOnce(t, roll, reply, "the base tab's reply")
	for _, send := range roll.listener.sendsOf(reply, "") {
		if send.key == reply+":steer" {
			t.Errorf("a base message sender sent the reply's message side under %s", send.key)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}
