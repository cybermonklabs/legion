//go:build twobuild

// The release-one rows each longer than a release-one row's own target allows. They run on the
// shared shards of dispatch_twobuild_same_test, over the templates its TestMain makes, and
// dispatch_twobuild_previous_test skips them (its skip), so each runs once. Their roll and helpers
// are twobuild_release_one_roll_test.go's, twobuild_release_one_ownerless_test.go's,
// twobuild_release_one_harness_test.go's, twobuild_release_one_reads_test.go's,
// twobuild_release_one_index_test.go's and twobuild_release_one_kept_expiry_test.go's.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// ───── (1) the base fails and doubles no release-1 post ────────────────────

// TestTheBaseFailsAndDoublesNoReleaseOnePostWhileItHoldsThePublisher: release 1 writes a direct
// post, a broadcast copy and an Ask Rewrite side question while a base process holds the publisher
// and runs its sweep. The base's sweep logs no error over them, and still settles a real
// undeliverable attempt (a comment attempt whose mention its comment no longer holds) queued behind
// more than one sweep batch (deliverySweepBatch, 100) of release-1 attempts read as owed. A later
// direct message the base writes to S and a later issue mention of S each reach S once and on
// time. The base publishes no copy of a direct post's event to the session and sends none of
// release 1's posts.
func TestTheBaseFailsAndDoublesNoReleaseOnePostWhileItHoldsThePublisher(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	held := startReleaseOneBaseHolds(t, roll)
	base, s := held.base, held.s

	crowded := releaseOneDirectPosts(t, held.head, releaseOneSessionID(), "Release-1 post %d ahead of the undeliverable attempt.", 101)
	ageReleaseOneAttempts(t, roll.database, crowded...)
	comment := releaseOneMention(t, base, held.issue, "A comment whose mention an edit removed.")
	undeliverable := releaseOneSessionID()
	releaseOneExecAttempts(t, roll.database, "write the attempt whose mention is gone", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		values ($1::uuid, 'session:' || $2, 1, 'steer', $2, 'pending', now() - interval '2 minutes')`, comment, undeliverable)

	settled := awaitReleaseOneAttempt(t, roll.database, comment, 1, "the base's sweep to settle the undeliverable attempt behind the crowd",
		func(a releaseOneAttempt) bool { return a.State != "pending" })
	if settled.State != "failed" {
		t.Errorf("the undeliverable attempt settled %q, want failed: %+v", settled.State, settled)
	}
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps over release 1's posts while the base held the publisher")
	every := append(slices.Clone(held.posts), crowded...)
	for _, post := range every {
		if sends := roll.listener.sendsOf(post, ""); len(sends) > 0 {
			t.Errorf("release-1 post %s was sent while the base held the publisher: %+v", post, sends)
		}
	}
	requireReleaseOneNoFailedAttempt(t, roll.database, "while the base held the publisher", every...)
	if lines := releaseOneErrorLines(base, every...); len(lines) > 0 {
		t.Errorf("the base's sweep logged errors over release 1's posts:\n%s", strings.Join(lines, "\n"))
	}
	for _, post := range []string{held.direct, held.copies[s]} {
		if copied := releaseOneOutboxCopies(t, roll, s, post); len(copied) > 0 {
			t.Errorf("the base published %d copies of %s's event to %s: %v", len(copied), post, s, copied)
		}
	}

	later := releaseOneDirectMessage(t, base, s, "The base's later direct message.", "steer", nil)
	mention := releaseOneMention(t, base, held.issue, "The base's later mention of S.", "session:"+s)
	requireReleaseOneDeliveredOnce(t, roll, later, s, releaseOneOnTime, "the base's later direct message")
	requireReleaseOneDeliveredOnce(t, roll, mention, s, releaseOneOnTime, "the base's later issue mention")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// releaseOneDirectPosts writes count of alice's direct posts to session on p, eight at a time, the
// one numbered i with fmt.Sprintf(format, i) as its body, and answers their ids in that order: more
// than a sweep batch of posts written one after another runs past a row's budget, and no row reads
// the order of their writes.
func releaseOneDirectPosts(t *testing.T, p *dispatchProcess, session, format string, count int) []string {
	t.Helper()
	bodies := make([]string, count)
	for index := range count {
		bodies[index] = jsonBody(t, map[string]any{"body": fmt.Sprintf(format, index), "delivery": "steer"})
	}
	ids, failures := make([]string, count), make([]string, count)
	turns := make(chan struct{}, 8)
	var written sync.WaitGroup
	for index := range count {
		written.Add(1)
		turns <- struct{}{}
		go func() {
			defer written.Done()
			defer func() { <-turns }()
			header := asReleaseOneKeyed(uuid.NewString())
			header.Set("Content-Type", "application/json")
			answer, err := p.trySend(http.MethodPost, "/api/v1/agents/"+session+"/comments", bodies[index], header)
			var read struct {
				ID string `json:"id"`
			}
			switch {
			case err != nil:
				failures[index] = err.Error()
			case answer.status != http.StatusCreated || json.Unmarshal(answer.body, &read) != nil || read.ID == "":
				failures[index] = fmt.Sprintf("%s", answer)
			default:
				ids[index] = read.ID
			}
		}()
	}
	written.Wait()
	for index, failure := range failures {
		if failure != "" {
			t.Fatalf("alice's direct post %d to %s: %s, want 201 naming its id", index, session, failure)
		}
	}
	return ids
}

// releaseOneStreamCopy is one message the stream holds on a session's subject.
type releaseOneStreamCopy struct {
	subject, msgID string
	data           []byte
}

// releaseOneStreamCopies is every message the stream holds on one of session's subjects (its
// agent subject under any project, and its legacy one) whose data names post.
func releaseOneStreamCopies(t *testing.T, js natsgo.JetStreamContext, session, post string) []releaseOneStreamCopy {
	t.Helper()
	subscription, err := js.SubscribeSync("notifications.agent.>", natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the session subjects: %v", err)
	}
	defer func() { _ = subscription.Unsubscribe() }()
	var copies []releaseOneStreamCopy
	for {
		msg, err := subscription.NextMsg(time.Second)
		if err != nil {
			return copies
		}
		if (msg.Subject == contracts.LegacyAgentSubject(session) || strings.HasSuffix(msg.Subject, "."+session)) &&
			strings.Contains(string(msg.Data), post) {
			copies = append(copies, releaseOneStreamCopy{subject: msg.Subject, msgID: msg.Header.Get(natsgo.MsgIdHdr), data: msg.Data})
		}
	}
}

// releaseOneOutboxCopies is each copy releaseOneStreamCopies reads of post on session's subjects
// that no send the listener stand-in answered published: a copy the outbox's publisher put there.
func releaseOneOutboxCopies(t *testing.T, roll *releaseOneRoll, session, post string) []releaseOneStreamCopy {
	t.Helper()
	sent := map[string]bool{}
	for _, send := range roll.listener.sends() {
		sent[send.msgID] = true
	}
	var copies []releaseOneStreamCopy
	for _, copied := range releaseOneStreamCopies(t, roll.js, session, post) {
		if !sent[copied.msgID] {
			copies = append(copies, copied)
		}
	}
	return copies
}

func TestACarriedPendingAttemptIsSentOnceUnderItsMessageKeyAfterTheBaseStops(t *testing.T) {
	t.Parallel()
	testCarriedPendingAttemptIsSentOnceUnderItsMessageKey(t, false)
}

func TestACarriedPendingAttemptIsSentOnceUnderItsMessageKeyWhileTheBaseLives(t *testing.T) {
	t.Parallel()
	testCarriedPendingAttemptIsSentOnceUnderItsMessageKey(t, true)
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
	// Release 1's intent pass reads the message's intent at its insert's notice and again only at
	// its next recheck (earlierBuildRecheck, 15 s); the wake has it read the intent again now,
	// beside the live base, and the span covers that pass and three sweeps.
	releaseOneExec(t, roll.database, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps while a base process serves")
	roll.listener.requireNoSend(t, releaseOneSweep, "while a base process serves", message, carried.pending)
	roll.markPhase(t, "no send while the base serves")
	stop(t, base)
	// The stop ends the last serving base process's registration; the strand's killed one would read
	// live until its window lapses, so the row lapses it now, as the registry reads it then. Nothing
	// notifies release 1 of either: release 1 reads them at its intent pass's next recheck
	// (earlierBuildRecheck), and the notice an intent's insert sends wakes that pass now.
	lapseReleaseOneRegistrations(t, roll.database, roll.build.commit)
	releaseOneExec(t, roll.database, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
	requireReleaseOneDeliveredOnce(t, roll, message, s, releaseOneRelayWait, "the base's direct message once the base ended")
	requireReleaseOneDeliveredOnce(t, roll, carried.pending, carried.sessions[0], releaseOneRelayWait, "the carried attempt once the base ended")
	roll.markPhase(t, "sends once the base ended")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the base ended")
	roll.markPhase(t, "sweeps after the sends")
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
// intent's and its attempt's created_at put 48 hours back, since the rule reads the database's
// clock), release 1 relays a base message intent once while a base process is live.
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
	roll.markPhase(t, "no send before 48 hours")
	releaseOneExec(t, roll.database, "move the intent 48 hours back", `
		update delivery_intents set created_at = now() - interval '48 hours 1 minute', claimed_at = null
		where post_id = $1::uuid and state = 'pending'`, message)
	// Release 1 adopts the attempt with the intent only a claim's lapse after the attempt's own
	// creation and claim (adoptableAtSQL), which the moved clock puts past as well.
	releaseOneExec(t, roll.database, "move the attempt 48 hours back", `
		update comment_deliveries set created_at = created_at - interval '48 hours 1 minute',
		       claimed_at = claimed_at - interval '48 hours 1 minute'
		where comment_id = $1::uuid and state = 'pending'`, message)
	// An update notifies nothing, and release 1 reads again only every 15 s (earlierBuildRecheck)
	// whether to leave the intent to the live base: the notice an intent's insert sends wakes its
	// intent pass, as the moved clock's intent would have been read at its insert.
	releaseOneExec(t, roll.database, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
	send := requireReleaseOneDeliveredOnce(t, roll, message, s, releaseOneRelayWait, "the base message intent at 48 hours")
	roll.markPhase(t, "the relay at 48 hours")
	if send.sender != releaseOneHeadSender {
		t.Errorf("the %s build relayed the 48-hour intent, want release 1", send.sender)
	}
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the 48-hour relay")
	roll.markPhase(t, "sweeps after the relay")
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
	// The listener records the send before the relay commits its outcome. Moving a live
	// claim between the attempt and intent updates would make that settle lose its claim.
	settled := awaitReleaseOneAttempt(t, roll.database, reply, 1, "the base tab's reply to commit its delivery outcome",
		func(a releaseOneAttempt) bool { return a.State != model.DeliveryStatePending })
	if settled.State != model.DeliveryStateSent {
		t.Fatalf("the base tab's reply settled %+v, want sent", settled)
	}
	roll.markPhase(t, "the reply's send")
	awaitReleaseOneClaimsLapsed(t, roll.database, "the base tab's reply", reply)
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the base's sweeps after the reply's claims lapsed")
	roll.markPhase(t, "sweeps after the claims lapsed")
	requireReleaseOneKeysOnce(t, roll, reply, "the base tab's reply")
	for _, send := range roll.listener.sendsOf(reply, "") {
		if send.key == reply+":steer" {
			t.Errorf("a base message sender sent the reply's message side under %s", send.key)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (18) a killed head's sends are finished once after a rollback ────────

// TestAKilledHeadsSendsAreFinishedOnceAfterARollback: a release-1 process is killed while it sends
// a direct post, a retry of a carried post and a carried attempt. Then the base alone, past the
// claim's lapse, neither fails nor sends the first two and publishes the carried attempt at most
// once under the message's send key; once release 1 serves again, each attempt is published once
// under each key, counted on the session subjects.
func TestAKilledHeadsSendsAreFinishedOnceAfterARollback(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	// No base process is killed here: release 1 leaves what a live base process may send to it, and
	// a killed one stays live in the registry until its window lapses, which this row does not test.
	carried := seedReleaseOneCarried(t, roll, "RKH")
	releaseOneLapseClaims(t, roll.database, carried.pending)
	// The retried carried post goes to another session than the carried attempt's: release 1 sends
	// to one session in order, so a retry to that session would wait behind the held attempt. It is
	// a copy whose attempt was sent: the third copy's pending attempt is the base's own to fail once
	// it ages past its bound, which is no attempt of release 1's.
	var retried, retriedTo string
	releaseOneScan(t, roll.database, "pick a sent carried broadcast copy to another session", `
		select m.id::text, m.target from messages m where m.id = any($1::uuid[]) and m.target <> 'session:' || $2
		  and not exists (select from message_deliveries d where d.message_id = m.id and d.state = 'pending')
		order by m.id limit 1`,
		[]any{carried.shapes[storetest.ShapeBroadcast], carried.sessions[0]}, &retried, &retriedTo)
	s := releaseOneSessionID()
	hold := roll.listener.hold(func(sender, _ string) bool { return sender == releaseOneHeadSender })
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	post := releaseOneDirectPost(t, head, s, "A release-1 post whose send a kill cuts short.", "steer", nil)
	requireReleaseOneStatus(t, "release 1's retry of the carried post", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+retried+"/deliveries",
		map[string]any{"delivery": "steer", "target": retriedTo}, asReleaseOnePerson()), http.StatusCreated)
	t.Logf("the direct post is %s, the retried carried post %s, the carried attempt's post %s", post, retried, carried.pending)
	for _, of := range []string{post, retried, carried.pending} {
		roll.listener.awaitArrival(t, releaseOneRelayWait, "release 1's send of "+of, func(a releaseOneArrival) bool {
			return a.sender == releaseOneHeadSender && strings.HasPrefix(a.key, of)
		})
	}
	killReleaseOneProcess(t, head)
	lapseReleaseOneHolds(t, roll.database)
	hold.Release()
	ageReleaseOneAttempts(t, roll.database, post, retried, carried.pending)
	roll.markPhase(t, "release 1's sends and the kill")

	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base after the rollback")
	awaitReleaseOneClaimsLapsed(t, roll.database, "the killed head's claims", post, retried, carried.pending)
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the base alone's sweeps after the killed head's claims lapsed")
	roll.markPhase(t, "the base alone's sweeps")
	for _, of := range []string{post, retried} {
		if sends := roll.listener.sendsOf(of, releaseOneBaseSender); len(sends) > 0 {
			t.Errorf("the base alone sent release 1's attempt of %s: %+v", of, sends)
		}
		requireReleaseOneNoFailedAttempt(t, roll.database, "the base alone", of)
	}
	if sends := roll.listener.sendsOf(carried.pending, releaseOneBaseSender); len(sends) > 1 || (len(sends) == 1 && sends[0].key != carried.pending+":steer") {
		t.Errorf("the base alone published the carried attempt %d times or under another key than its message's: %+v", len(sends), sends)
	}
	stop(t, base)
	roll.markPhase(t, "the base's stop")
	head = roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1 again")
	requireReleaseOneDeliveredOnce(t, roll, post, s, releaseOneRelayWait, "the killed head's direct post")
	requireReleaseOneDeliveredOnce(t, roll, carried.pending, carried.sessions[0], releaseOneRelayWait, "the carried attempt")
	roll.listener.awaitSends(t, retried, 1, releaseOneRelayWait, "the killed head's retry")
	roll.markPhase(t, "release 1's sends after the rollback")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the killed head's sends were finished")
	for _, of := range []string{post, retried, carried.pending} {
		requireReleaseOneKeysOnce(t, roll, of, "a killed head's send finished after the rollback")
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (19) base writes between the triggers and the copy are equal after it ─

// TestBaseWritesBetweenTheTriggersAndTheCopyAreEqualAfterIt: release 1's migrations are applied
// through the mirror's arm (f-migrations (M6)), the base writes, edits, deletes and settles moved
// posts through its API, with a base comment-route reply to a carried post written there, whose
// attempts, mentions and refs the copy's delete leaves; then release 1's migrations and its copy of
// the moved posts run, and release 1's CopyMovedEmbeddings reaches done, and each moved post's and
// attempt's two sides are equal.
func TestBaseWritesBetweenTheTriggersAndTheCopyAreEqualAfterIt(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	carried := strandReleaseOneCarried(t, roll, "RBT")
	if err := roll.database.MigrateThrough(testwait.Context(t), releaseOneArmMigration); err != nil {
		t.Fatalf("migrate through the mirror's arm: %v", err)
	}
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	s := carried.sessions[0]
	written := releaseOneIssueMessage(t, base, carried.issue, "A base message written between the triggers and the copy.", "session:"+s, nil)
	requireReleaseOneStatus(t, "the base's edit", releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+carried.shapes[storetest.ShapeIssueMessage][0],
		map[string]any{"body": "An issue message edited between the triggers and the copy."}, asReleaseOnePerson()), http.StatusOK)
	requireReleaseOneStatus(t, "the base's delete", releaseOneCall(t, base, http.MethodDelete, "/api/v1/messages/"+carried.shapes[storetest.ShapeEdited][0],
		nil, asReleaseOnePerson()), http.StatusOK)
	requireReleaseOneDeliveredOnce(t, roll, written, s, releaseOneOnTime, "the base's new message")
	requireReleaseOneStatus(t, "S settles the base's new message with an answer", releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+written+"/reply",
		releaseOneSessionAnswer(s, "S answers between the triggers and the copy.", 1), agentBearer()), http.StatusCreated)
	routed := releaseOneID(t, "the base's comment-route reply to a carried post", releaseOneCall(t, base, http.MethodPost, "/api/v1/issues/"+carried.issue+"/comments",
		map[string]any{"body": "A base comment-route reply to the carried post, citing " + carried.issue + ".", "reply_to": carried.shapes[storetest.ShapeIssueMessage][0],
			"mentions": []map[string]string{{"target": "session:" + s}}}, asReleaseOnePerson()), http.StatusCreated)
	requireReleaseOneDeliveredOnce(t, roll, routed, s, releaseOneOnTime, "the base's comment-route reply")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 1, "the base's sweep over its writes before the copy")
	stop(t, base)
	if err := roll.database.Migrate(testwait.Context(t)); err != nil {
		t.Fatalf("run release 1's migrations: %v", err)
	}
	storetest.CopyMovedPosts(t, roll.database)
	awaitReleaseOneCopyDone(t, roll.database)
	for _, diff := range releaseOneMovedDiffs(t, roll.database) {
		t.Error(diff)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// releaseOneMeaningPick waits until p's search for q at at (the present where at is "") answers a
// meaning hit of post that names a block, and answers that block: the covered block the search
// picked from the hit's window.
func releaseOneMeaningPick(t *testing.T, p *dispatchProcess, post, q, at string) string {
	t.Helper()
	path := "/api/v1/search?" + url.Values{"q": {q}, "limit": {"50"}}.Encode()
	if at != "" {
		path += "&as_of=" + url.QueryEscape(at)
	}
	hit := testwait.Until(t, "the meaning hit of "+post+" for "+q+" at "+cmpOr(at, "the present"), func() (releaseOneSearchHit, bool) {
		answer := releaseOneCall(t, p, http.MethodGet, path, nil, asReleaseOnePerson())
		if answer.status != http.StatusOK {
			return releaseOneSearchHit{}, false
		}
		var page struct {
			Results []releaseOneSearchHit `json:"results"`
		}
		if err := json.Unmarshal(answer.body, &page); err != nil {
			t.Fatalf("decode the search for %s: %v: %s", q, err, answer)
		}
		hit, found := releaseOneFound(page.Results, post)
		return hit, found && hit.BlockID != nil
	})
	return *hit.BlockID
}

// releaseOneBlockIDs is the block id of each block the comment id holds now, in position order.
func releaseOneBlockIDs(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	return releaseOneStrings(t, database, "read the blocks of "+id,
		`select block_id from comment_blocks where comment_id = $1::uuid and position is not null order by position`, id)
}

// ───── (7) the carried history reads on release 1 alone ─────────────────────

// releaseOneRecordedMessage is a message as the base left it, read before release 1's migrations.
type releaseOneRecordedMessage struct {
	ID, Author, Body string
	IssueKey         *string
	Deleted          bool
}

// TestTheCarriedHistoryReadsOnTheHeadAlone: the shapes c-carry-history lists are seeded as the base
// leaves them (storetest.SeedMessageShapes) beside a keyed message write through the base's API, a
// message with no issue to a role among them. With the base stopped and release 1 alone, booted
// until it announces its build: each recorded message reads as its comment; the role post is
// refused by id, by prefix and by reference to a session and read by the person scope, and a
// census tick while it has no owner gives its node the author and role:R; after release 1's relay
// names session S, S reads it by id and by reference, and after one census tick the node's parties
// are the author and session:S. Each reference resolves now and at a cut before the migrations, a
// moved issue post is found and its meaning hit carries a block_id once embeddings_copy.done is
// set, no reader's search finds the moved direct message by words or by meaning, at the present
// or at a cut, the keyed write repeated answers its first post, the carried records read through
// their readers, and of the shapes' attempts only the pending ones are published, each once under
// its message's send key.
func TestTheCarriedHistoryReadsOnTheHeadAlone(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	fake := startAzureEmbeddingsFake(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	issue := roll.makeIssue(t, base, "RCH")
	keyed := uuid.NewString()
	keyedBody := map[string]any{"body": "A keyed message the base wrote before the migrations."}
	keyedPost := releaseOneID(t, "the base's keyed write", releaseOneCall(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/messages", keyedBody, asReleaseOneKeyed(keyed)), http.StatusCreated)
	stop(t, base)
	sessions := [3]string{releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID()}
	role := "r-ch-" + strings.ToLower(uniqueProjectKey(t, "R"))
	shapes := releaseOneShapes(t, roll.database, issue, sessions, role)
	var cut string
	releaseOneScan(t, roll.database, "read the cut before the migrations", `select to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`, nil, &cut)
	var recorded []releaseOneRecordedMessage
	var raw []byte
	releaseOneScan(t, roll.database, "record the messages", `
		select coalesce(json_agg(json_build_object('ID', id::text, 'Author', author::text, 'Body', body, 'IssueKey', issue_key, 'Deleted', deleted_at is not null)), '[]')
		from messages where id = any($1::uuid[])`, []any{append(shapes.IDs(), keyedPost)}, &raw)
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatalf("decode the recorded messages: %v", err)
	}
	settled := map[string]bool{}
	for _, id := range shapes.IDs() {
		if releaseOneCount(t, roll.database, "count the message's pending attempts",
			`select count(*) from message_deliveries where message_id = $1::uuid and state = 'pending'`, id) == 0 {
			settled[id] = true
		}
	}

	rolePost := shapes[storetest.ShapeRoleNoSession][0]
	roll.listener.setRole(role, sessions[0])
	// Release 1's relay writes the holder it resolves onto the attempt, and so makes it the post's
	// owner, when it takes the intent and before it sends (recordCommentIntentResolution); the
	// intent's own back-off keeps it from taking the intent until the ownerless reads are done.
	releaseOneExec(t, roll.database, "keep the role post's intent in back-off", `
		update delivery_intents set next_attempt_at = now() + interval '1 hour' where post_id = $1::uuid and state = 'pending'`, rolePost)
	releaseCensus := holdWorkerLeases(t, "the census ticks", roll.database, []string{docs.BlockIndexLease})
	broker := ciphertokentest.NewStubBroker(t)
	head := roll.startHead(t, releaseOneEmbedderEnv(fake, releaseOneHeadSender), releaseOneBrokerEnv(t, broker))
	sToken := releaseOneTokenReader(broker, ciphertokentest.NewCaller(t), sessions[0], roll.project)
	testwait.Until(t, "release 1 to announce its build", func() (int, bool) {
		announced := releaseOneCount(t, roll.database, "read the announcements", `select count(*) from server_build_announcements where commit = $1`, roll.executable.stamp)
		return announced, announced > 0
	})
	for _, message := range recorded {
		comment := releaseOneComment(t, head, message.ID)
		if comment["body"] != message.Body && !message.Deleted {
			t.Errorf("the comment of message %s reads %q, the message %q", message.ID, comment["body"], message.Body)
		}
		if issueKey, _ := comment["issue_key"].(string); (message.IssueKey == nil) != (issueKey == "") || (message.IssueKey != nil && *message.IssueKey != issueKey) {
			t.Errorf("the comment of message %s is on issue %q, the message on %v", message.ID, issueKey, message.IssueKey)
		}
		if message.Deleted && comment["deleted_at"] == nil {
			t.Errorf("the comment of the deleted message %s is not deleted", message.ID)
		}
	}
	if owner, _ := releaseOneOwner(t, roll.database, rolePost); owner != "" {
		t.Fatalf("the role post took owner %q before its ownerless reads", owner)
	}
	alice := graphstore.PartyPerson(dispatchTestLogin)
	requireReleaseOneReads(t, head, issue, rolePost, sToken, false, "the role post with no owner")
	requireReleaseOneReads(t, head, issue, rolePost, releaseOnePersonReader(), true, "the role post with no owner")
	runReleaseOneCensusTick(t, roll.database)
	requireReleaseOneParties(t, roll.database, rolePost, []string{alice, "role:" + role}, "the role post with no owner")
	releaseOneEndBackOff(t, roll.database, rolePost)
	requireReleaseOneDeliveredOnce(t, roll, rolePost, sessions[0], releaseOneRelayWait, "the role post's attempt to S")
	testwait.Until(t, "the role post's owner to become S", func() (string, bool) {
		owner, _ := releaseOneOwner(t, roll.database, rolePost)
		return owner, owner == sessions[0]
	})
	for read, status := range releaseOneReadStatuses(t, head, issue, rolePost, sToken) {
		if read != "by prefix" && status != http.StatusOK {
			t.Errorf("S's read of the role post %s answered %d, want 200", read, status)
		}
	}
	runReleaseOneCensusTick(t, roll.database)
	requireReleaseOneParties(t, roll.database, rolePost, []string{alice, "session:" + sessions[0]}, "after release 1's relay named S and a census tick")
	releaseCensus()
	// Release 1 copies the moved posts' windows in its block index's pass, which its process skipped
	// at its start while the test held the census lease: a new process makes it at its start, once
	// the first has ended and the period served so far is forgotten, which no step of this row needs.
	stop(t, head)
	forgetReleaseOnePasses(t, roll.database)
	head = roll.startHead(t, releaseOneEmbedderEnv(fake, releaseOneHeadSender), releaseOneBrokerEnv(t, broker))

	cited := shapes[storetest.ShapeCitesMessage][1]
	citing := shapes[storetest.ShapeCitesMessage][0]
	references := requireReleaseOneStatus(t, "the reference read", releaseOneCall(t, head, http.MethodGet,
		"/api/v1/references?"+url.Values{"to": {"dispatch://" + issue + "/message/" + cited}}.Encode(), nil, asReleaseOnePerson()), http.StatusOK)
	if !strings.Contains(string(references.body), citing) {
		t.Errorf("the reference read of %s does not name the citing post %s: %s", cited, citing, references)
	}
	// GET /api/v1/references keeps no history (asOfNoHistory); the reference's own address,
	// dispatch://<issue>/message/<id>, is read at a cut through the route it names.
	for id, holds := range map[string]string{cited: "The cited message.", citing: cited} {
		at := requireReleaseOneStatus(t, "the read of "+id+" at the cut before the migrations", releaseOneCall(t, head, http.MethodGet,
			"/api/v1/issues/"+issue+"/messages/"+id+"?as_of="+url.QueryEscape(cut), nil, asReleaseOnePerson()), http.StatusOK)
		if !strings.Contains(string(at.body), holds) {
			t.Errorf("the reference dispatch://%s/message/%s read at %s does not hold %q: %s", issue, id, cut, holds, at)
		}
	}

	if _, found := releaseOneFound(releaseOneSearch(t, head, "An issue message", releaseOnePersonReader()), shapes[storetest.ShapeIssueMessage][0]); !found {
		t.Errorf("the person scope's search does not find the moved issue message")
	}
	testwait.Until(t, "the vector copy to record done", func() (bool, bool) {
		var done bool
		releaseOneScan(t, roll.database, "read embeddings_copy", `select coalesce(bool_and(done), false) from embeddings_copy`, nil, &done)
		return done, done
	})
	// The seed wrote the moved issue message's window with no vector, so release 1's scan embeds its
	// twin on its own clock; the meaning hit reads that vector.
	releaseOneEmbeddedBefore(t, roll.database, "comment", shapes[storetest.ShapeIssueMessage][0])
	if hit, found := releaseOneFound(releaseOneSearch(t, head, "An issue message", releaseOnePersonReader()), shapes[storetest.ShapeIssueMessage][0]); !found || hit.BlockID == nil {
		t.Errorf("the moved issue message's hit after the vector copy is %+v (found %v), want a meaning hit carrying a block_id", hit, found)
		t.Logf("release 1's whole answer: %s", releaseOneCall(t, head, http.MethodGet,
			"/api/v1/search?"+url.Values{"q": {"An issue message"}, "limit": {"50"}}.Encode(), nil, asReleaseOnePerson()))
		t.Logf("the moved issue message's windows: %v", releaseOneStrings(t, roll.database, "read the moved issue message's windows", `
			select kind || ' ' || id || ' ' || coalesce(covers::text, '') || ' vector=' || (embedding is not null)::text || ' model=' || coalesce(model, '')
			from embeddings where id like 'message/' || $1 || '#%' or id like 'comment/' || $1 || '#%' order by kind, id`, shapes[storetest.ShapeIssueMessage][0]))
	}
	// Search finds no direct post, as it finds no direct message at the base: under no reader, by
	// its words or, once the vector copy is done, by meaning, at the present or at a cut.
	direct := shapes[storetest.ShapePendingDirect][0]
	for _, reader := range []releaseOneReader{releaseOnePersonReader(), releaseOneOpenViewer(), releaseOneSessionReader(sessions[0]), releaseOneSessionReader(sessions[2])} {
		for _, at := range []string{"", cut} {
			if hit, found := releaseOneFound(releaseOneSearchAt(t, head, "direct message still on its way", reader, at), direct); found {
				t.Errorf("%s's search at %s finds the moved direct message: %+v, want no direct post found", reader.name, cmpOr(at, "the present"), hit)
			}
		}
	}

	again := releaseOneCall(t, head, http.MethodPost, "/api/v1/issues/"+issue+"/messages", keyedBody, asReleaseOneKeyed(keyed))
	if releaseOneAnsweredID(t, again) != keyedPost {
		t.Errorf("the keyed write repeated on release 1 answered %s, want the first post %s", again, keyedPost)
	}
	history := requireReleaseOneStatus(t, "the edited message's history", releaseOneCall(t, head, http.MethodGet,
		"/api/v1/comments/"+shapes[storetest.ShapeEdited][0]+"/history", nil, asReleaseOnePerson()), http.StatusOK)
	if !strings.Contains(string(history.body), "The first text.") {
		t.Errorf("the edited message's history on release 1 lacks its first text: %s", history)
	}
	for _, diff := range releaseOneMovedDiffs(t, roll.database) {
		t.Errorf("a carried record: %s", diff)
	}

	awaitReleaseOneClaimsLapsed(t, roll.database, "the carried attempts", shapes.IDs()...)
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "release 1's sweeps after the carried attempts' claims lapsed")
	for _, id := range shapes.IDs() {
		sends := roll.listener.sendsOf(id, "")
		if settled[id] && len(sends) > 0 {
			t.Errorf("release 1 published the settled attempt of %s: %+v", id, sends)
		}
		for key, count := range roll.listener.keysOf(id) {
			if count != 1 || !strings.HasSuffix(key, ":steer") && !strings.HasSuffix(key, ":btw") && !strings.HasSuffix(key, ":aside") {
				t.Errorf("release 1 published %s %d times under %s, want once under its message's send key", id, count, key)
			}
		}
	}
	if sends := roll.listener.sendsOf(direct, ""); len(sends) != 1 || sends[0].key != direct+":steer" {
		t.Errorf("the lapsed pending attempt of %s was published %+v, want once under %s:steer", direct, sends, direct)
	}
}

// ───── (28) the vector pass holds each owner key until it commits ───────────

// TestTheVectorPassHoldsEachOwnerKeyUntilItCommits: the test holds the block-index and forms leases
// and runs docs.CopyMovedEmbeddingsBatch, built at the head, from the test binary in a transaction
// it keeps open after the batch's write. First, while another transaction holds a park twin's row
// as an embed commit does, a batch ends with no deadlock and writes nothing. Then, while the copying
// batch stays open, the base's embed scan claims the eligible comment_block twin of a pending window
// of batch owner A, whose embed waits on the owner's message-side key; the base deletes batch post
// B through its API, which waits on the issue's owner lock the batch holds; and release 1's comment
// route deletes batch post C, held at the same owner lock. After the commit the comment side holds
// A's vector as the base wrote it and nothing of B, neither side holds a window of C, and the next
// run of the copy reaches done.
func TestTheVectorPassHoldsEachOwnerKeyUntilItCommits(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneIndexRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	var a, b, c string
	base, indexer := roll.writeThenStartIndexedBase(t, func(base *dispatchProcess) {
		issue := roll.makeIssue(t, base, "RVK")
		a = releaseOneIssueMessage(t, base, issue, "Batch owner A holds alpharelease words.", "", nil)
		b = releaseOneIssueMessage(t, base, issue, "Batch post B holds bravorelease words.", "", nil)
		c = releaseOneIssueMessage(t, base, issue, "Batch post C holds charlierelease words.", "", nil)
	})
	for _, post := range []string{a, b, c} {
		releaseOneEmbeddedBefore(t, roll.database, "message", post)
	}
	stop(t, base, indexer)
	pending := releaseOnePendingWindow(t, roll.database, a, "A pending window of A holding deltarelease words.")
	releaseIndex := roll.holdIndex(t, "the vector pass's row")
	// Release 1's migrate step runs before any release-1 process, so before its vector pass: the
	// step's drain of the copied posts' texts takes the owner locks the batch below holds.
	roll.migrateLane(t, roll.executable)
	roll.migrated = true
	twin := "comment/" + strings.TrimPrefix(pending, "message/")
	ctx := testwait.Context(t)

	holder, err := roll.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select 1 from embeddings where kind = 'comment_block' and id = $1 for update`, twin); err != nil {
		t.Fatalf("hold A's park twin as an embed commit does: %v", err)
	}
	held, err := roll.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := docs.CopyMovedEmbeddingsBatch(ctx, held); err != nil || done {
		t.Errorf("a batch beside a held park twin answered done=%v err=%v, want neither done nor an error, and no deadlock", done, err)
	}
	_ = held.Rollback(ctx)
	_ = holder.Rollback(ctx)

	const copiedWindows = `select count(*) from embeddings where kind = 'comment_block' and embedding is not null and split_part(id, '#', 1) = any($1::text[])`
	owners := []string{"comment/" + a, "comment/" + b, "comment/" + c}
	if copied := releaseOneCount(t, roll.database, "count the posts' copied windows", copiedWindows, owners); copied != 0 {
		t.Fatalf("%d windows of the batch's posts hold a vector on the comment side before the vector pass's batch, want none", copied)
	}
	// The copy lists windows in id order, a few to a batch, and the seed's moved posts have windows
	// of their own, so the row commits each batch that copies only those, as the pass's run would,
	// and keeps open the batch that copies A's window: it holds A's keys and the issue's owner lock,
	// which B's and C's deletes take. A batch that meets a post another transaction holds writes
	// nothing and keeps no lock it took, so it is tried again. Its statements run under no deadline
	// of their own, so a wait that gives up shows its last read.
	var batch pgx.Tx
	background := context.Background()
	cursorOf := func(tx pgx.Tx) string {
		var cursor string
		if err := tx.QueryRow(background, `select coalesce(cursor, '') from embeddings_copy where singleton`).Scan(&cursor); err != nil {
			_ = tx.Rollback(background)
			t.Fatalf("read the copy's cursor: %v", err)
		}
		return cursor
	}
	testwait.Until(t, "a batch of the vector pass to copy A's window (the last batch's answer)", func() (string, bool) {
		tx, err := roll.database.Pool.Begin(background)
		if err != nil {
			t.Fatal(err)
		}
		before := cursorOf(tx)
		done, err := docs.CopyMovedEmbeddingsBatch(background, tx)
		if err != nil {
			_ = tx.Rollback(background)
			t.Fatalf("the vector pass's batch: %v", err)
		}
		var copied int
		if err := tx.QueryRow(background, copiedWindows, []string{"comment/" + a}).Scan(&copied); err != nil {
			_ = tx.Rollback(background)
			t.Fatalf("count the windows of A the batch copied: %v", err)
		}
		if copied > 0 {
			batch = tx
			return fmt.Sprintf("done=%v, %d windows of A copied", done, copied), true
		}
		if after := cursorOf(tx); after != before {
			if err := tx.Commit(background); err != nil {
				t.Fatalf("commit a batch of other windows: %v", err)
			}
			return "a batch copied the windows up to " + after + ", none of A's", false
		}
		if done {
			_ = tx.Rollback(background)
			t.Fatalf("the copy reached its end at %s with no window of A copied", before)
		}
		var holders string
		_ = tx.QueryRow(background, `
			select coalesce(string_agg(distinct a.application_name || ' ' || coalesce(a.state, '') || ' ' || l.locktype, '; '), '')
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.granted and l.pid <> pg_backend_pid() and a.datname = current_database() and l.locktype in ('advisory', 'tuple')`).Scan(&holders)
		_ = tx.Rollback(background)
		return fmt.Sprintf("a batch held at %s wrote nothing; other sessions' advisory and row locks: %s", before, holders), false
	})
	defer func() { _ = batch.Rollback(context.Background()) }()
	base = roll.startIndexedBase(t)
	// The base's embed scan runs at its start, then on its timer or a notice: the notice has it claim
	// A's twin now, behind the batch's key.
	releaseOneExec(t, roll.database, "wake the base's embed scan", `select pg_notify('dispatch_embeddings', '')`)
	head := roll.startHead(t)
	deleted := make(chan httpAnswer, 2)
	go func() {
		answer, _ := base.trySend(http.MethodDelete, "/api/v1/messages/"+b, "", asReleaseOnePerson())
		deleted <- answer
	}()
	go func() {
		answer, _ := head.trySend(http.MethodDelete, "/api/v1/comments/"+c, "", asReleaseOnePerson())
		deleted <- answer
	}()
	testwait.Until(t, "3 backends to queue behind the vector pass's batch (the count last read)", func() (string, bool) {
		select {
		case answer := <-deleted:
			t.Fatalf("a delete answered %s while the vector pass's batch held its post's owner lock, want it held until the commit", answer)
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, batch)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d waiting", waiting), waiting >= 3
	})
	if err := batch.Commit(ctx); err != nil {
		t.Fatalf("commit the vector pass's batch: %v", err)
	}
	for range 2 {
		if answer := testwait.Receive(t, "a delete held behind the batch", deleted); answer.status != http.StatusOK && answer.status != http.StatusNoContent {
			t.Errorf("a delete held behind the batch answered %s", answer)
		}
	}
	testwait.Until(t, "the base to embed A's twin once the batch committed", func() ([]releaseOneWindow, bool) {
		windows := releaseOneWindows(t, roll.database, "comment", a)
		return windows, slices.ContainsFunc(windows, func(w releaseOneWindow) bool { return w.ID == twin && w.Vector })
	})
	if calls := roll.fake.textCalls("release-one-" + releaseOneBaseSender)["A pending window of A holding deltarelease words."]; calls != 1 {
		t.Errorf("the base embedded A's pending window %d times, want once", calls)
	}
	if windows := releaseOneWindows(t, roll.database, "comment", b); len(windows) > 0 {
		t.Errorf("the comment side holds windows of the deleted post B: %+v", windows)
	}
	for _, side := range []string{"comment", "message"} {
		if windows := releaseOneWindows(t, roll.database, side, c); len(windows) > 0 {
			t.Errorf("the %s side holds windows of C, deleted through release 1's comment route: %+v", side, windows)
		}
	}
	releaseIndex()
	awaitReleaseOneCopyDone(t, roll.database)
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (30) the migration carries the index debt of each moved post ─────────

// TestTheMigrationCarriesTheIndexDebtOfEachMovedPost: seeded through the base before release 1's
// migrations with moved posts X, which owes blocks, windows, a grammar pass and a forms pass, Y,
// which owes windows alone, Q, which holds a committed row in every paired table, Z, whose message
// window is pending at the migration, and Z2, whose pending window a base scan claims before the
// migration, its call held by the fixture. While the base's claim on Z2's twin is current, release
// 1's scan, which takes Z's twin, leaves Z2's; once the claim is moved past by SQL, as it would
// lapse, release 1's scan takes it. Right after the migrations both sides hold the same owed
// records of X, Y and Q and no owed record of any other moved post; after a drain settles Q's
// records on one side, both sides are equal again; Z's twin is claimable, Z is embedded once and
// its vector carries back to its parked row; Z2 is embedded once; and with the base stopped, two
// release-1 ticks index and embed X and Y alone. The migrate step records the block texts of
// revision 1 of a moved post P that the base embedded, and a search for the second of P's three
// paragraphs names that block on P's meaning hit, at the present and at a cut. A base edit of P
// after that drain, revision 2, changes P's second block in place and adds a fourth; while the
// index lease is held, each of the five readers (CurrentItemBlockText, ItemBlockAt, the target
// texts, and the covered-block pick at the present and at a cut) gives revision 2's exact text of
// each from the body, and once the lease is free
// the arm records revision 2. A base edit R1 then a comment-route edit R2 in one tick read R2's
// text; a base edit that removes a block gives no text for it; and a base delete leaves no queue
// row of the deleted post and no revision's text.
func TestTheMigrationCarriesTheIndexDebtOfEachMovedPost(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneIndexRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 3)
	z2Text := "Z2's pending window holds echorelease words."
	z2Held, releaseZ2 := roll.fake.hold(func(text string) bool { return strings.Contains(text, "echorelease") })
	defer releaseZ2()
	var issue, z2 string
	base, indexer := roll.writeThenStartIndexedBase(t, func(base *dispatchProcess) {
		issue = roll.makeIssue(t, base, "RDB")
		z2 = releaseOneIssueMessage(t, base, issue, z2Text, "", nil)
	})
	testwait.Receive(t, "the base's scan to claim Z2's window and call the embedder", z2Held)
	q := releaseOneIssueMessage(t, base, issue, "Q cites "+issue+" and holds foxrelease words.", "", nil)
	p := releaseOneIssueMessage(t, base, issue, releaseOneParagraphs("papa", 3), "", nil)
	// Q and P are windowed at the first pass of a third base process, started once the two before
	// it, which made theirs, have ended and their served period is forgotten: no step of this row
	// needs a served period to hold a pass back. Z2's held call ends with its process, before the
	// migrations, as it would at the base's stop.
	stop(t, base, indexer)
	forgetReleaseOnePasses(t, roll.database)
	base = roll.startIndexedBase(t)
	releaseOneEmbeddedBefore(t, roll.database, "message", q)
	releaseOneEmbeddedBefore(t, roll.database, "message", p)
	var cut string
	releaseOneScan(t, roll.database, "read the cut after P's windows were embedded", `select to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`, nil, &cut)
	releaseIndex := roll.holdIndex(t, "the index debt", base)
	x := releaseOneIssueMessage(t, base, issue, "X cites "+issue+" and owes golfrelease blocks.", "", nil)
	y := releaseOneIssueMessage(t, base, issue, "Y owes windows of hotelrelease alone.", "", nil)
	releaseOneExec(t, roll.database, "leave Y owing windows alone", `
		insert into message_block_state (message_id, body_sha256, owed_at, windows_owed_at)
		values ($1::uuid, 'y', null, now())
		on conflict (message_id) do update set owed_at = null, windows_owed_at = now()`, y)
	z := releaseOneIssueMessage(t, base, issue, "Z holds indiarelease words.", "", nil)
	// Z's window of its one block, pending at the migrations: the base wrote Z's blocks, and its
	// windows wait behind the index lease the test holds. A window id that names no block of Z would
	// be retired by release 1's window arm, as a window that stands for no block is.
	pendingZ := "message/" + z + "#b1"
	releaseOneExec(t, roll.database, "write Z's pending window", `
		insert into embeddings (kind, id, text_snapshot, content_hash, covers, next_attempt_at)
		values ('message_block', $1, $2, encode(sha256(convert_to($2, 'UTF8')), 'hex'), array['b1'], now())`,
		pendingZ, "Z holds indiarelease words.")
	stop(t, base)
	beforeTheCopy := releaseOneEmbeddedWindows(t, roll.database)
	if err := roll.database.Migrate(testwait.Context(t)); err != nil {
		t.Fatalf("run release 1's migrations: %v", err)
	}
	copyReleaseOneMovedPosts(t, roll.database)
	// A window the base embedded before the migrations has no twin until the vector copy reaches
	// its post (releaseOneUncopiedWindow); the full pairing is read once the copy is done.
	for _, diff := range releaseOneMovedDiffsAllowing(t, roll.database, releaseOneUncopiedWindow(t, roll.database, beforeTheCopy)) {
		t.Errorf("right after the migrations: %s", diff)
	}
	if owed := releaseOneMovedOwedNotOf(t, roll.database, x, y, q, z, z2); owed != 0 {
		t.Errorf("right after the migrations %d owed records name other moved posts, want none", owed)
	}
	twinZ := "comment/" + strings.TrimPrefix(pendingZ, "message/")
	if claimable := releaseOneCount(t, roll.database, "read Z's twin", `
		select count(*) from embeddings where kind = 'comment_block' and id = $1 and embedding is null and next_attempt_at <= now()`, twinZ); claimable != 1 {
		t.Errorf("Z's comment_block twin is not claimable right after the migrations")
	}
	// The base's claim on Z2's window, carried to its twin.
	var z2ClaimedUntil time.Time
	releaseOneScan(t, roll.database, "read the base's claim on Z2's twin", `
		select coalesce(max(next_attempt_at), now()) from embeddings
		where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 and embedding is null`, []any{z2}, &z2ClaimedUntil)
	// No process runs until release 1's starts, so a call of Z2's text that reaches the fixture from
	// here on is release 1's: a base call that came again before the migrations is let go.
	select {
	case <-z2Held:
	default:
	}

	head := roll.startIndexedHead(t)
	// Release 1's scan has run once it has taken Z's twin, claimable since the migrations. Z2's twin
	// must then still hold the base's claim and no vector, and release 1 must have called the fixture
	// with none of Z2's text: a scan that took it while the base's claim stood would embed it twice.
	testwait.Until(t, "release 1's scan to take Z's twin", func() (bool, bool) {
		var taken bool
		releaseOneScan(t, roll.database, "read Z's twin", `
			select coalesce(bool_or(embedding is not null or next_attempt_at > now()), false) from embeddings
			where kind = 'comment_block' and id = $1`, []any{twinZ}, &taken)
		return taken, taken
	})
	var current, kept bool
	releaseOneScan(t, roll.database, "read Z2's twin against the base's claim", `
		select now() < $2::timestamptz, coalesce(bool_and(next_attempt_at = $2::timestamptz and embedding is null), false)
		from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`,
		[]any{z2, z2ClaimedUntil}, &current, &kept)
	if !current {
		t.Fatalf("the base's claim on Z2's twin lapsed at %s before release 1's scan was read, so the row cannot tell that scan leaves a claimed twin", z2ClaimedUntil)
	}
	select {
	case <-z2Held:
		kept = false
	default:
	}
	if !kept {
		t.Fatalf("release 1's scan took Z2's twin while the base's claim on it stood, until %s: %v", z2ClaimedUntil, releaseOneStrings(t, roll.database, "read Z2's twin", `
			select id || ' next=' || next_attempt_at::text || ' vector=' || (embedding is not null)::text
			from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 order by id`, z2))
	}
	// An update notifies nothing, so the notice a write sends on the embedding queue's channel
	// (embedqueue.WakeChannel) wakes release 1's scan, which otherwise waits for the claim's old end.
	if moved := releaseOneExec(t, roll.database, "move the base's claim on Z2's twin past", `
		update embeddings set next_attempt_at = now() - interval '1 second'
		where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 and embedding is null`, z2); moved == 0 {
		t.Fatalf("Z2 has no twin waiting for a vector to move the base's claim of")
	}
	releaseOneExec(t, roll.database, "wake release 1's scan", `select pg_notify('dispatch_embeddings', '')`)
	testwait.Receive(t, "release 1's scan to take Z2's twin once the base's claim on it is past", z2Held)
	releaseZ2()
	awaitReleaseOneCopyDone(t, roll.database)
	covers := releaseOneStrings(t, roll.database, "read the blocks P's window covers", `
		select block from embeddings e cross join unnest(e.covers) with ordinality as covered(block, place)
		where e.kind = 'comment_block' and e.id like 'comment/' || $1 || '#%' order by e.id, covered.place`, p)
	if len(covers) != 3 {
		t.Fatalf("P's one window covers %v, want its three paragraphs", covers)
	}
	// Revision 1's block texts are the migrate step's, which drains the queue the copy filled before
	// release 1 serves.
	if recorded := releaseOneCount(t, roll.database, "count P's revision-1 block texts",
		`select count(*) from comment_block_texts where comment_id = $1::uuid and revision = 1 and text is not null`, p); recorded != len(covers) {
		t.Errorf("the migrate step recorded %d of P's revision-1 block texts, want its %d blocks'", recorded, len(covers))
	}
	// The fixture embeds hashed words, so a query reaches search's meaning floor (0.25) only sharing
	// enough words with P's window; P's second block alone holds every word of this one.
	for _, at := range []string{"", cut} {
		if block := releaseOneMeaningPick(t, head, p, "papa1 papa1x papa paragraph 1 holds words", at); block != covers[1] {
			t.Errorf("the meaning hit of P at %s names block %s, want %s, the covered block its words are in and not the window's first", cmpOr(at, "the present"), block, covers[1])
		}
	}
	// Revision 2 changes P's second block in place and adds a fourth. The arm records its texts only
	// once the index lease is free, so until then each reader gives them from the body. Only
	// revision 2's text of the second block holds every word of the pick's query below, so a pick
	// that read revision 1's text of it would name another block.
	before := releaseOneBlockIDs(t, roll.database, p)
	editor := roll.startIndexedBase(t)
	paragraphs := strings.Split(releaseOneParagraphs("papa", 3), "\n\n")
	paragraphs[1] = "Revised paragraph 1 holds papa2 papa2x papa2 papa2x and quebecrevised words."
	paragraphs = append(paragraphs, "Added paragraph 3 holds romeoadded words of its own.")
	revised := strings.Join(paragraphs, "\n\n")
	requireReleaseOneStatus(t, "the base's edit of P after the migrate step", releaseOneCall(t, editor, http.MethodPatch, "/api/v1/messages/"+p,
		map[string]any{"body": revised}, asReleaseOnePerson()), http.StatusOK)
	var revision int
	releaseOneScan(t, roll.database, "read P's revision", `select revision from comment_block_state where comment_id = $1::uuid`, []any{p}, &revision)
	after := releaseOneBlockIDs(t, roll.database, p)
	split := itemblocks.Split(revised)
	if len(before) != 3 || len(after) != 4 || len(split) != 4 {
		t.Fatalf("P's blocks are %v before the base's edit and %v after it, its revised body splits into %d, want 3, 4 and 4", before, after, len(split))
	}
	changed, added := after[1], after[3]
	if changed != before[1] {
		t.Errorf("the base's edit gave P's second block the id %s, want it kept as %s", changed, before[1])
	}
	if slices.Contains(before, added) {
		t.Errorf("the base's edit gave P's added block the id %s, which revision 1 already held", added)
	}
	revisedTexts := map[string]string{changed: split[1].Text, added: split[3].Text}
	ctx := testwait.Context(t)
	for block, want := range revisedTexts {
		var node string
		releaseOneScan(t, roll.database, "read the node of P's block "+block, `select node_id from comment_blocks where comment_id = $1::uuid and block_id = $2`, []any{p, block}, &node)
		if current, err := refs.CurrentItemBlockText(ctx, roll.database.Pool, refs.ItemComment, node); err != nil || current != want {
			t.Errorf("CurrentItemBlockText of P's block %s gives %q (%v), want revision %d's %q", block, current, err, revision, want)
		}
		if pinned, err := refs.ItemBlockAt(ctx, roll.database.Pool, refs.ItemComment, p, block, revision); err != nil || pinned.Text == nil || *pinned.Text != want {
			t.Errorf("ItemBlockAt of P's block %s at revision %d gives %+v (%v), want %q", block, revision, pinned, err, want)
		}
		target := refs.Target{Kind: refs.ItemComment.BlockKind(), ID: refs.ItemComment.WindowOwnerKey(p) + "#" + block}
		if texts, _, err := refs.BlockTexts(ctx, roll.database.Pool, model.Actor{}, []refs.Target{target}); err != nil || texts[target] != want {
			t.Errorf("the target text of P's block %s is %q (%v), want revision %d's %q", block, texts[target], err, revision, want)
		}
	}
	var revisedCut string
	releaseOneScan(t, roll.database, "read the cut after the base's edit of P", `select to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`, nil, &revisedCut)
	for _, at := range []string{"", revisedCut} {
		if block := releaseOneMeaningPick(t, head, p, "papa2 papa2x quebecrevised revised paragraph holds words", at); block != changed {
			t.Errorf("the meaning hit of P for revision %d's words at %s names block %s, want %s, the block revision %d gives them", revision, cmpOr(at, "the present"), block, changed, revision)
		}
	}
	stop(t, editor)
	releaseIndex()
	// Release 1's first process skipped its first pass while the test held the leases; a second
	// one makes it at its start.
	roll.startIndexedHead(t)
	awaitReleaseOneDrained(t, roll.database, "release 1 to index and embed X, Y, Z and Z2", x, y, z, z2)
	testwait.Until(t, fmt.Sprintf("the texts arm to record revision %d of P's changed and added blocks", revision), func() (map[string]string, bool) {
		recorded := map[string]string{}
		for _, row := range releaseOneStrings(t, roll.database, "read P's recorded texts", `
			select block_id || ' ' || coalesce(text, '') from comment_block_texts where comment_id = $1::uuid and revision = $2`, p, revision) {
			block, text, _ := strings.Cut(row, " ")
			recorded[block] = text
		}
		return recorded, recorded[changed] == revisedTexts[changed] && recorded[added] == revisedTexts[added]
	})
	requireReleaseOneEmbeddedOnce(t, roll, "release 1's ticks", x, y, z, z2)
	requireReleaseOneIndexedOnce(t, roll.database, "release 1's ticks", x)
	for _, diff := range releaseOneMovedDiffs(t, roll.database) {
		t.Errorf("after the drain: %s", diff)
	}
	if equal := releaseOneCount(t, roll.database, "compare Z's parked row with its twin", `
		select count(*) from embeddings m join embeddings c on c.kind = 'comment_block' and c.id = 'comment/' || substr(m.id, 9)
		where m.kind = 'message_block' and m.id = $1 and m.embedding is not null and m.embedding = c.embedding`, pendingZ); equal != 1 {
		t.Errorf("Z's vector did not carry back to its parked row: %v", releaseOneStrings(t, roll.database, "read Z's window rows", `
			select kind || ' ' || id || ' moved=' || moved::text || ' vector=' || (embedding is not null)::text || ' embedded_hash_is_content='
			       || (embedded_hash is not distinct from content_hash)::text || ' next=' || next_attempt_at::text
			from embeddings where id in ($1, 'comment/' || substr($1, 9)) order by kind`, pendingZ))
	}

	blocks := requireReleaseOneStatus(t, "X's blocks on release 1", releaseOneCall(t, head, http.MethodGet, "/api/v1/comments/"+x+"/blocks", nil, asReleaseOnePerson()), http.StatusOK)
	if !strings.Contains(string(blocks.body), "golfrelease") {
		t.Errorf("X's blocks on release 1 give no text from its body: %s", blocks)
	}
	testwait.Until(t, "the texts arm to record X's blocks", func() (int, bool) {
		held := releaseOneCount(t, roll.database, "count X's block texts", `select count(*) from comment_block_texts where comment_id = $1::uuid`, x)
		return held, held > 0
	})
	base = roll.startIndexedBase(t)
	releaseIndex = roll.holdIndex(t, "one tick of two edits", base, head)
	requireReleaseOneStatus(t, "the base's edit R1", releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+x,
		map[string]any{"body": "X cites " + issue + " in R1 with julietrelease words."}, asReleaseOnePerson()), http.StatusOK)
	requireReleaseOneStatus(t, "release 1's edit R2", releaseOneCall(t, head, http.MethodPatch, "/api/v1/comments/"+x,
		map[string]any{"body": "X cites " + issue + " in R2 with kilorelease words."}, asReleaseOnePerson()), http.StatusOK)
	blocks = requireReleaseOneStatus(t, "X's blocks before the next tick", releaseOneCall(t, head, http.MethodGet, "/api/v1/comments/"+x+"/blocks", nil, asReleaseOnePerson()), http.StatusOK)
	if !strings.Contains(string(blocks.body), "kilorelease") || strings.Contains(string(blocks.body), "julietrelease") {
		t.Errorf("X's blocks after R1 then R2 do not read R2's text alone: %s", blocks)
	}
	releaseIndex()
	requireReleaseOneStatus(t, "the base's delete of X", releaseOneCall(t, base, http.MethodDelete, "/api/v1/messages/"+x, nil, asReleaseOnePerson()), http.StatusOK)
	if rows := releaseOneCount(t, roll.database, "count X's queued texts", `select count(*) from comment_block_texts_owed where comment_id = $1::uuid`, x); rows != 0 {
		t.Errorf("the texts queue holds %d rows of X right after its delete", rows)
	}
	blocks = releaseOneCall(t, head, http.MethodGet, "/api/v1/comments/"+x+"/blocks", nil, asReleaseOnePerson())
	if strings.Contains(string(blocks.body), "kilorelease") {
		t.Errorf("a read of the deleted X gives its text: %s", blocks)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (31) each window of a moved post is embedded once ────────────────────

// releaseOneParkedWholeText writes, by SQL as the base's queue leaves one, a pending whole-text
// message row of post, whose windows hold no vector, so retireWholeText keeps it.
func releaseOneParkedWholeText(t *testing.T, database *store.Store, post string) {
	t.Helper()
	releaseOneExec(t, database, "write the pending whole-text row of "+post, `
		insert into embeddings (kind, id, text_snapshot, content_hash, covers, next_attempt_at)
		values ('message', 'message/' || $1, 'The whole text of the post.', encode(sha256(convert_to('The whole text of the post.', 'UTF8')), 'hex'),
		        array['message/' || $1], now())`, post)
}

// TestEachWindowOfAMovedPostIsEmbeddedOnce: seeded before the migration with a pending whole-text
// message row of a moved post whose windows have no vector; both builds write and edit moved posts
// while the test holds both leases, A's edit rewriting an embedded window at the same position,
// release 1 editing post D, embedded before the migration, before the vector pass reaches it, and
// release 1 editing moved post C, whose carried pending rows stay parked. Phase one frees the leases
// with only the base running, so the base drains; phase two repeats the writes and frees them with
// only release 1 running. In each phase each post is indexed once and each window text embedded
// once, every paired table holds the same records on both sides after each write step, no scan of
// either build claims or writes a row of kind message_block or message, and while only parked rows
// are pending neither build's scan logs an error.
func TestEachWindowOfAMovedPostIsEmbeddedOnce(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneIndexRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	var issue, d, c string
	var spread []string
	base, indexer := roll.writeThenStartIndexedBase(t, func(base *dispatchProcess) {
		issue = roll.makeIssue(t, base, "RWO")
		d = releaseOneIssueMessage(t, base, issue, releaseOneParagraphs("delta", 3), "", nil)
		c = releaseOneIssueMessage(t, base, issue, releaseOneParagraphs("carriedc", 2), "", nil)
		for _, stem := range []string{"echospread", "foxtrotspread", "golfspread", "indiaspread", "julietspread", "kilospread"} {
			spread = append(spread, releaseOneIssueMessage(t, base, issue, releaseOneParagraphs(stem, 2), "", nil))
		}
	})
	for _, post := range append([]string{d, c}, spread...) {
		releaseOneEmbeddedBefore(t, roll.database, "message", post)
	}
	// The vector copy's batch is 3 windows (docs/moved_embeddings_copy.go), so one batch between the
	// phases stops short of the last window only past that many.
	if windows := len(releaseOneEmbeddedWindows(t, roll.database)); windows <= 3 {
		t.Fatalf("the base embedded %d windows before the migrations, want more than one batch of the vector copy (3)", windows)
	}
	stop(t, base, indexer)
	releaseOneParkedWholeText(t, roll.database, c)
	releaseOnePendingWindow(t, roll.database, c, "A carried pending window of C holding limarelease words.")
	beforeTheCopy := releaseOneEmbeddedWindows(t, roll.database)
	if err := roll.database.Migrate(testwait.Context(t)); err != nil {
		t.Fatalf("run release 1's migrations: %v", err)
	}
	copyReleaseOneMovedPosts(t, roll.database)
	// A window the base embedded before the migrations has no twin until the vector copy reaches
	// it (releaseOneUncopiedWindow): the copy first runs here in one batch before phase two's
	// writes, which leaves its cursor among the embedded posts (the spread posts carry them past
	// one batch), and then in phase two's drain; the full pairing is read once the copy is done.
	uncopied := releaseOneUncopiedWindow(t, roll.database, beforeTheCopy)
	parkedCalls := func() int { return roll.fake.textCalls("")["A carried pending window of C holding limarelease words."] }
	// The posts' windows the base embedded before the migrations are no scan's write after them.
	var migrated time.Time
	releaseOneScan(t, roll.database, "read the clock after the migrations", `select clock_timestamp()`, nil, &migrated)

	for phase, drainer := range []string{releaseOneBaseSender, releaseOneHeadSender} {
		// Each phase's processes start while the test holds the leases, so neither makes its first
		// pass; the drainer's build then drains at the first pass of a process of it started once
		// the leases are free, rather than a full interval (30 s) after its last pass. No process
		// runs when the served periods are forgotten, and no step of the row needs one.
		forgetReleaseOnePasses(t, roll.database)
		releaseIndex := roll.holdIndex(t, fmt.Sprintf("phase %d", phase+1))
		if phase == 1 {
			releaseOneCopyOneBatch(t, roll.database)
		}
		base = roll.startIndexedBase(t)
		head := roll.startIndexedHead(t)
		a := releaseOneIssueMessage(t, base, issue, releaseOneParagraphs(fmt.Sprintf("phase%dalpha", phase), 2), "", nil)
		for _, diff := range releaseOneMovedDiffsAllowing(t, roll.database, uncopied) {
			t.Errorf("phase %d, after the base's write: %s", phase+1, diff)
		}
		requireReleaseOneStatus(t, "the base's edit of A", releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+a,
			map[string]any{"body": releaseOneParagraphs(fmt.Sprintf("phase%drewritten", phase), 2)}, asReleaseOnePerson()), http.StatusOK)
		h := releaseOneID(t, "release 1's write", releaseOneCall(t, head, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": releaseOneParagraphs(fmt.Sprintf("phase%dhotel", phase), 2)}, asReleaseOnePerson()), http.StatusCreated)
		if phase == 0 {
			requireReleaseOneStatus(t, "release 1's edit of D", releaseOneCall(t, head, http.MethodPatch, "/api/v1/comments/"+d,
				map[string]any{"body": releaseOneParagraphs("delta", 3) + "\n\nOne more paragraph of D."}, asReleaseOnePerson()), http.StatusOK)
			requireReleaseOneStatus(t, "release 1's edit of C", releaseOneCall(t, head, http.MethodPatch, "/api/v1/comments/"+c,
				map[string]any{"body": releaseOneParagraphs("carriedc", 2) + "\n\nAn edit of C."}, asReleaseOnePerson()), http.StatusOK)
		}
		for _, diff := range releaseOneMovedDiffsAllowing(t, roll.database, uncopied) {
			t.Errorf("phase %d, after the writes: %s", phase+1, diff)
		}
		var drainers []*dispatchProcess
		if drainer == releaseOneBaseSender {
			stop(t, head)
			releaseIndex()
			drainers = []*dispatchProcess{base, roll.startIndexedBase(t)}
		} else {
			stop(t, base)
			releaseIndex()
			drainers = []*dispatchProcess{head, roll.startIndexedHead(t)}
		}
		awaitReleaseOneDrained(t, roll.database, fmt.Sprintf("the %s build to drain phase %d", drainer, phase+1), a, h)
		requireReleaseOneIndexedOnce(t, roll.database, fmt.Sprintf("phase %d", phase+1), h)
		requireReleaseOneEmbeddedOnce(t, roll, fmt.Sprintf("phase %d", phase+1), a, h)
		// A parked row holding its comment twin's vector got it from the mirror, which carries a
		// twin's vector back to its parked row (row 30's Z); no scan claimed it.
		const scanWritten = `from embeddings m where m.kind in ('message_block', 'message') and m.embedding is not null and m.embedded_at > $2
			  and m.id not like 'message/' || $1 || '#%'
			  and not (m.next_attempt_at >= timestamptz '9999-01-01' and exists (
			        select 1 from embeddings c where c.kind = case m.kind when 'message_block' then 'comment_block' else 'comment' end
			           and c.id = mirror_window_twin(m.id, 'comment') and c.embedding = m.embedding))`
		if claimed := releaseOneCount(t, roll.database, "count message-kind rows a scan wrote", `select count(*) `+scanWritten, d, migrated); claimed != 0 {
			t.Errorf("phase %d: a scan embedded %d message-kind rows, want none: %v", phase+1, claimed, releaseOneStrings(t, roll.database, "read the message-kind rows a scan wrote", `
				select m.id || ' next=' || m.next_attempt_at::text || ' model=' || coalesce(m.model, '') `+scanWritten+` order by m.id`, d, migrated))
		}
		for _, p := range []*dispatchProcess{base, head, drainers[1]} {
			if lines := releaseOneErrorLines(p); len(lines) > 0 {
				t.Errorf("phase %d: a scan logged errors while only parked rows were pending:\n%s", phase+1, strings.Join(lines, "\n"))
			}
		}
		stop(t, drainers...)
	}
	awaitReleaseOneCopyDone(t, roll.database)
	for _, diff := range releaseOneMovedDiffs(t, roll.database) {
		t.Errorf("once the vector copy is done: %s", diff)
	}
	// C's pending window is parked on the message side; only its comment twin, claimable from the
	// migration until release 1's edit of C replaces it, may be embedded, once.
	if calls := parkedCalls(); calls > 1 {
		t.Errorf("C's carried pending window was embedded %d times; its parked message row is claimed by no scan, so at most its comment twin is, once", calls)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (34) a direct post drained by both builds keeps its references ───────

// releaseOneQueueTables is every owed-record queue a post's index writes a row of.
var releaseOneQueueTables = []string{
	"block_grammar_owed", "refs_grammar_owed", "refs_forms_owed", "refs_decisions_forms_owed",
	"refs_decisions_forms_seed_owed", "refs_result_forms_owed", "refs_store_forms_owed",
}

// releaseOneQueueRows is how many rows of kind and id the queues hold, by table.
func releaseOneQueueRows(t *testing.T, database *store.Store, kind, id string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	for _, table := range releaseOneQueueTables {
		rows[table] = releaseOneCount(t, database, "count "+table, fmt.Sprintf(`select count(*) from %s where kind = $1 and id = $2`, table), kind, id)
	}
	return rows
}

// TestADirectPostDrainedByBothBuildsKeepsItsReferences: a moved direct post, no issue and no
// document, whose text cites a block and an issue, and a release-1 reply in its conversation, owe a
// block index and reference queue rows on the comment side, and right after the queue write, before
// any drain, the message side holds no queue row of either; the test frees the leases with only the
// base running, so the base drains, then repeats with a new post and frees them with only release 1
// running. In each phase each post's blocks and references are written once in effect, each window
// text is embedded once, no (message, X) queue row exists, and the base has deleted none of their
// references.
func TestADirectPostDrainedByBothBuildsKeepsItsReferences(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneIndexRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	var issue, cited string
	base, indexer := roll.writeThenStartIndexedBase(t, func(base *dispatchProcess) {
		issue = roll.makeIssue(t, base, "RDR")
		cited = releaseOneIssueMessage(t, base, issue, "A post whose block the direct posts cite: papa.", "", nil)
	})
	awaitReleaseOneDrained(t, roll.database, "the base to index the cited post", cited)
	var block string
	releaseOneScan(t, roll.database, "read a block of the cited post", `select block_id from comment_blocks where comment_id = $1::uuid order by block_id limit 1`, []any{cited}, &block)
	stop(t, base, indexer)
	s := releaseOneSessionID()
	for phase, drainer := range []string{releaseOneBaseSender, releaseOneHeadSender} {
		// Each phase's processes start while the test holds the leases, so neither makes its first
		// pass; the drainer's build then drains at the first pass of a process of it started once
		// the leases are free, rather than a full interval (30 s) after its last pass. No process
		// runs when the served periods are forgotten, and no step of the row needs one.
		forgetReleaseOnePasses(t, roll.database)
		releaseIndex := roll.holdIndex(t, fmt.Sprintf("phase %d", phase+1))
		head := roll.startIndexedHead(t)
		base := roll.startIndexedBase(t)
		text := fmt.Sprintf("Phase %d cites %s and dispatch://%s/message/%s#b-%s with quebec%d words.", phase+1, issue, issue, cited, block, phase)
		moved := releaseOneDirectMessage(t, base, s, text, "steer", nil)
		reply := releaseOneDirectPost(t, head, s, fmt.Sprintf("Release 1's reply in phase %d cites %s with romeo%d words.", phase+1, issue, phase), "steer", &moved)
		for name, post := range map[string]string{"moved": moved, "reply": reply} {
			t.Logf("phase %d: right after the writes the %s post %s holds refs %v and comment-side queue rows %v", phase+1, name, post,
				releaseOneStrings(t, roll.database, "read the refs of "+post, `select from_kind || ' ' || to_kind || ' ' || to_id from refs where from_id = $1 order by 1`, post),
				releaseOneQueueRows(t, roll.database, "comment", post))
		}
		for _, post := range []string{moved, reply} {
			for table, rows := range releaseOneQueueRows(t, roll.database, "message", post) {
				if rows != 0 {
					t.Errorf("phase %d: %s holds %d (message, %s) rows before any drain, want none", phase+1, table, rows, post)
				}
			}
		}
		var drainers []*dispatchProcess
		if drainer == releaseOneBaseSender {
			stop(t, head)
			releaseIndex()
			drainers = []*dispatchProcess{base, roll.startIndexedBase(t)}
		} else {
			stop(t, base)
			releaseIndex()
			drainers = []*dispatchProcess{head, roll.startIndexedHead(t)}
		}
		awaitReleaseOneDrained(t, roll.database, fmt.Sprintf("the %s build to drain phase %d", drainer, phase+1), moved, reply)
		requireReleaseOneIndexedOnce(t, roll.database, fmt.Sprintf("phase %d", phase+1), moved, reply)
		requireReleaseOneEmbeddedOnce(t, roll, fmt.Sprintf("phase %d", phase+1), moved, reply)
		for _, post := range []string{moved, reply} {
			for table, rows := range releaseOneQueueRows(t, roll.database, "message", post) {
				if rows != 0 {
					t.Errorf("phase %d: %s holds %d (message, %s) rows after the drain, want none", phase+1, table, rows, post)
				}
			}
			if refs := releaseOneCount(t, roll.database, "count the references of "+post,
				`select count(*) from refs where from_kind = 'comment' and from_id = $1`, post); refs == 0 {
				t.Errorf("phase %d: %s (moved %s, reply %s) holds no reference after the %s build drained it; its refs of every kind: %v",
					phase+1, post, moved, reply, drainer, releaseOneStrings(t, roll.database, "read every ref of "+post,
						`select from_kind || ' ' || to_kind || ' ' || to_id from refs where from_id = $1 order by 1`, post))
			}
		}
		stop(t, drainers...)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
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
	// The test holds the owner lock throughout, so the pass's cursor moves past the notices only if
	// the pass takes no owner lock for them. Another base pass may queue behind that lock as well,
	// so a queued backend alone names no pass.
	_, letGo := holdReleaseOneOwnerLock(t, roll.database, issue)
	first := endReleaseOneKeptCopy(t, roll, retried[carried], true)
	endReleaseOneKeptCopy(t, roll, retried[ownerless], false)
	last := endReleaseOneKeptCopy(t, roll, own, false)
	// A base write wakes the base's outbox, whose fallback pass runs the expiry pass right after it
	// (outbox serve), rather than at the pass's own 30 s tick. The issue is a new one, so its write
	// takes no lock the test holds.
	cursorWait := time.Now()
	base.createIssueIn(t, roll.project, "Release one kept-role wake", "# Spec\n\nA base write that wakes the base's outbox.\n")
	testwait.Until(t, "the base's kept-role expiry pass to read past the notices of release 1's attempts and of its own role message while the test holds the owner lock of "+
		issue+", taking no owner lock and reading no owner key for them ("+releaseOneLacksKeptExpirySkip+" where it does not)", func() (string, bool) {
		cursor := releaseOneKeptExpiryCursor(t, roll.database)
		return fmt.Sprintf("cursor %d, notices %d to %d", cursor, first, last), cursor >= last
	})
	t.Logf("phase=expiry cursor wait elapsed=%s", time.Since(cursorWait))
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
	// A base process prunes those records in its expiry pass at most once a period, and the one
	// serving pruned already; a base process started now prunes at its first pass as the outbox's
	// holder.
	stop(t, base)
	base = roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "a new base process")
	pruneWait := time.Now()
	testwait.Until(t, "the base's prune to delete the message-kind record of the end of "+ownerless+"'s copy past its 73 hours", func() ([]string, bool) {
		records := releaseOneKeptRecords(t, roll.database, aged)
		return records, !slices.Contains(records, listenerwire.DispatchPostMessage)
	})
	t.Logf("phase=base prune wait elapsed=%s", time.Since(pruneWait))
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

// ───── (17) leg (v): a pair to a role no session holds ──────────────────────

// TestAPairToAnUnheldRoleIsPublishedOnceUnderTheMessageKey: while release 1 holds the outbox and a
// base process serves, a base message Retry of a release-1 reply in a moved issue thread opens an
// attempt to a role R that no session holds, named by a message-kind intent M. After the last base
// process has ended, with M's relay held, a release-1 comment Retry in the attempt's mode takes it
// and commits a comment-kind intent C beside M; a base process then starts and the hold ends.
// Though a base process is live, release 1 publishes M in message form under the message's send
// key, and settles C with M's outcome and no send. The listener keeps the copy for R; a base
// process holds the outbox when the keep ends, and its kept-role expiry pass settles the attempt
// failed as main settles a message-kind copy, which the mirror carries to the comment side; once
// release 1 holds the outbox again, C stays settled. Counted on R's topic by a core subscriber, M
// is published once in all, nothing is published under C's key, and no build publishes the attempt
// again.
func TestAPairToAnUnheldRoleIsPublishedOnceUnderTheMessageKey(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t)
	issue := roll.makeIssue(t, base, "RPV")
	role := "r-pv-" + strings.ToLower(uniqueProjectKey(t, "R"))
	target := "role:" + role
	published := subscribeReleaseOneRoleTopic(t, roll, role)

	root := releaseOneIssueMessage(t, base, issue, "A moved issue thread for release 1's reply to the role.", "", nil)
	// The reply's first attempt is in another mode than the Retries', so its publish is under
	// neither M's key nor C's.
	reply := releaseOneID(t, "release 1's reply to the role in the moved thread", releaseOneCall(t, head, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A reply to the role, which the base retries.", "reply_to": root, "delivery": "btw", "mentions": []map[string]string{{"target": target}}},
		asReleaseOnePerson()), http.StatusCreated)
	first := awaitReleaseOneKeptCopy(t, roll, releaseOneHeadSender, listenerwire.DispatchPostComment, reply, role, 1)
	requireReleaseOneStatus(t, "the base's message Retry of the reply", releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+reply+"/deliveries",
		map[string]any{"delivery": "steer"}, asReleaseOnePerson()), http.StatusCreated)
	attempts := releaseOneAttempts(t, roll.database, reply)
	attempt := attempts[len(attempts)-1].Attempt
	m := releaseOneIntentOf(t, roll.database, reply, model.IntentPostMessage, attempt)
	// Release 1 leaves M to the base while a base process is live, and relays it at its first pass
	// once the base has ended, which would claim the attempt before the Retry could take it. A
	// back-off past the row's end holds that relay; the row ends it once C is committed, so one
	// pass reads M and C together.
	releaseOneExec(t, roll.database, "hold the relay of M", `
		update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1::uuid`, m.ID)
	roll.markPhase(t, "M committed")
	stop(t, base)
	lapseReleaseOneRegistrations(t, roll.database, roll.build.commit)
	awaitReleaseOneClaimsLapsed(t, roll.database, "the claim the base's Retry took", reply)
	retried := requireReleaseOneStatus(t, "release 1's comment Retry in the attempt's mode", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+reply+"/deliveries",
		map[string]any{"delivery": "steer", "target": target}, asReleaseOnePerson()), http.StatusCreated)
	if took := releaseOneAnsweredAttempt(t, retried); took != attempt {
		t.Fatalf("release 1's comment Retry answered attempt %d, want it to take attempt %d, which M names", took, attempt)
	}
	c := releaseOneIntentOf(t, roll.database, reply, model.IntentPostComment, attempt)
	if m = releaseOneIntentOf(t, roll.database, reply, model.IntentPostMessage, attempt); m.State != model.IntentPending || c.State != model.IntentPending {
		t.Fatalf("while the relay is held M reads %+v and C %+v, want both pending", m, c)
	}
	if m.Key != reply+":steer" || c.Key != reply+":"+target+":steer" {
		t.Fatalf("the pair's keys are M=%q and C=%q, want the message and comment send keys for steer", m.Key, c.Key)
	}
	if now := releaseOneAttempts(t, roll.database, reply); len(now) != len(attempts) {
		t.Fatalf("release 1's comment Retry changed the attempt count from %d to %d", len(attempts), len(now))
	}
	if first.key == c.Key || first.key == m.Key {
		t.Fatalf("the reply's first attempt was published under %q, a key of the pair (M %q, C %q)", first.key, m.Key, c.Key)
	}
	roll.markPhase(t, "C committed")

	base = roll.startBase(t)
	releaseOneExec(t, roll.database, "end the hold of the pair's relay", `
		update delivery_intents set next_attempt_at = null where post_id = $1::uuid and attempt = $2 and state = 'pending'`, reply, attempt)
	releaseOneExec(t, roll.database, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
	kept := awaitReleaseOneKeptCopy(t, roll, releaseOneHeadSender, listenerwire.DispatchPostMessage, reply, role, attempt)
	if kept.key != m.Key {
		t.Errorf("release 1 published the pair under %q, want M's key %q, the message's send key", kept.key, m.Key)
	}
	pair := testwait.Until(t, "release 1 to settle M, and C by the pass after M's settle", func() ([2]releaseOneIntent, bool) {
		pair := [2]releaseOneIntent{
			releaseOneIntentOf(t, roll.database, reply, model.IntentPostMessage, attempt),
			releaseOneIntentOf(t, roll.database, reply, model.IntentPostComment, attempt),
		}
		return pair, pair[0].State != model.IntentPending && pair[1].State != model.IntentPending
	})
	if pair[0].State != model.IntentQueued || pair[1].State != pair[0].State {
		t.Errorf("release 1 settled M as %+v and C as %+v, want M queued, as the listener kept its copy, and C with M's outcome", pair[0], pair[1])
	}
	roll.markPhase(t, "the pair's publish")

	stop(t, head)
	awaitReleaseOnePublisher(t, base, "the base")
	endReleaseOneKeptCopy(t, roll, kept, false)
	// A base write wakes the base's outbox, whose fallback pass runs the expiry pass right after it
	// (outbox serve), rather than at the pass's own 30 s tick.
	base.createIssueIn(t, roll.project, "Release one RPV wake", "# Spec\n\nA base write that wakes the base's outbox.\n")
	failed := awaitReleaseOneAttempt(t, roll.database, reply, attempt, "the base's kept-role expiry pass to settle the pair's attempt, which the mirror carries to the comment side",
		func(a releaseOneAttempt) bool { return a.State != model.DeliveryStateQueued })
	if want := model.KeptDeliveryExpiredError(false); failed.State != model.DeliveryStateFailed || failed.Error == nil || *failed.Error != want {
		t.Errorf("the pair's attempt reads %+v after its kept copy's end, want it failed with %q", failed, want)
	}
	roll.markPhase(t, "the base's expiry settle")

	head = roll.startHead(t)
	stop(t, base)
	awaitReleaseOnePublisher(t, head, "release 1 again")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps once release 1 holds the outbox again")
	for _, settled := range pair {
		if now := releaseOneIntentOf(t, roll.database, reply, settled.Kind, attempt); now.State != settled.State {
			t.Errorf("the %s intent of the pair read %s once settled and %s once release 1 holds the outbox again", settled.Kind, settled.State, now.State)
		}
	}
	if now := releaseOneAttemptOf(t, roll.database, reply, target, attempt); now.State != model.DeliveryStateFailed {
		t.Errorf("the pair's attempt reads %+v once release 1 holds the outbox again, want it failed", now)
	}
	if sources := published.sourcesOf(m.Key); len(sources) == 0 || slices.ContainsFunc(sources, func(source string) bool {
		return source != bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: reply})
	}) {
		t.Errorf("M's role-topic publishes name source events %v, want the message %s", sources, reply)
	}
	published.mu.Lock()
	wireErrors := slices.Clone(published.errors)
	published.mu.Unlock()
	if len(wireErrors) != 0 {
		t.Errorf("the role-topic publishes broke their wire contract: %v", wireErrors)
	}
	if info, err := roll.js.StreamInfo(published.stream); err != nil || info.State.Msgs != 2 {
		t.Errorf("the role-topic stream reads %+v, %v, want two stored copies: the first attempt and M, with duplicate publishes dropped", info, err)
	}
	if keys, want := published.of(reply), map[string]int{first.key: 1, m.Key: 1}; !maps.Equal(keys, want) {
		t.Errorf("role %s's topic took the reply's publishes %v, want %v: the first attempt's once, M's once in all, and nothing under C's key %q",
			role, keys, want, c.Key)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

type releaseOneIntent struct {
	ID      string `json:"id"`
	Kind    string `json:"post_kind"`
	Attempt int    `json:"attempt"`
	State   string `json:"state"`
	Key     string `json:"dedupe_id"`
}

func releaseOneIntentOf(t *testing.T, database *store.Store, post, kind string, attempt int) releaseOneIntent {
	t.Helper()
	var raw []byte
	releaseOneScan(t, database, fmt.Sprintf("read the %s intents of attempt %d of %s", kind, attempt, post), `
		select coalesce(json_agg(json_build_object('id', id::text, 'post_kind', post_kind, 'attempt', attempt,
		       'state', state, 'dedupe_id', dedupe_id) order by created_at, id), '[]')
		from delivery_intents where post_id = $1::uuid and post_kind = $2 and attempt = $3`, []any{post, kind, attempt}, &raw)
	var intents []releaseOneIntent
	if err := json.Unmarshal(raw, &intents); err != nil {
		t.Fatalf("decode the intents of %s: %v", post, err)
	}
	if len(intents) != 1 {
		t.Fatalf("attempt %d of %s holds %d %s intents, want one: %+v", attempt, post, len(intents), kind, intents)
	}
	return intents[0]
}

// releaseOneRoleTopic counts, by key, the publishes a core subscriber to a role's topic receives:
// every publish, a repeat under one key that a stream's duplicate window drops included.
type releaseOneRoleTopic struct {
	mu      sync.Mutex
	keys    map[string]int
	sources map[string][]string
	errors  []string
	stream  string
}

func subscribeReleaseOneRoleTopic(t *testing.T, roll *releaseOneRoll, role string) *releaseOneRoleTopic {
	t.Helper()
	conn := testnats.Connect(t, roll.nats)
	t.Cleanup(conn.Close)
	stream := "RELEASE_ONE_ROLE_PAIR"
	if _, err := roll.js.AddStream(&natsgo.StreamConfig{
		Name: stream, Subjects: []string{contracts.RoleTopicPrefix + role},
		Storage: natsgo.MemoryStorage, Duplicates: time.Minute,
	}); err != nil {
		t.Fatalf("capture role %s's topic in a duplicate-dropping stream: %v", role, err)
	}
	topic := &releaseOneRoleTopic{keys: map[string]int{}, sources: map[string][]string{}, stream: stream}
	if _, err := conn.Subscribe(contracts.RoleTopicPrefix+role, func(msg *natsgo.Msg) {
		var item contracts.Envelope
		err := json.Unmarshal(msg.Data, &item)
		topic.mu.Lock()
		defer topic.mu.Unlock()
		if err != nil || msg.Header.Get(natsgo.MsgIdHdr) != bus.ForwardMsgID(item.DedupeKey, msg.Subject) {
			topic.errors = append(topic.errors, fmt.Sprintf("decode=%v, Nats-Msg-Id=%q, dedupe key=%q, subject=%q",
				err, msg.Header.Get(natsgo.MsgIdHdr), item.DedupeKey, msg.Subject))
		}
		key := strings.TrimPrefix(item.DedupeKey, bus.PublishDedupePrefix)
		topic.keys[key]++
		topic.sources[key] = append(topic.sources[key], item.SourceEventID)
	}); err != nil {
		t.Fatalf("subscribe to role %s's topic: %v", role, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription to role %s's topic: %v", role, err)
	}
	return topic
}

func (r *releaseOneRoleTopic) of(post string) map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	of := map[string]int{}
	for key, count := range r.keys {
		if strings.HasPrefix(key, post+":") {
			of[key] = count
		}
	}
	return of
}

func (r *releaseOneRoleTopic) sourcesOf(key string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sources[key])
}
