//go:build twobuild

// The release-one rows each longer than a release-one row's own target allows. They run on the
// shared shards of dispatch_twobuild_same_test, over the templates its TestMain makes, and
// dispatch_twobuild_previous_test skips them (its skip), so each runs once. Their roll and helpers
// are twobuild_release_one_roll_test.go's, twobuild_release_one_ownerless_test.go's,
// twobuild_release_one_harness_test.go's, twobuild_release_one_reads_test.go's,
// twobuild_release_one_index_test.go's and twobuild_release_one_kept_expiry_test.go's.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	releaseOneExec(t, roll.database, "write the attempt whose mention is gone", `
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

// ───── (17) release 1 sends what a base process opened, at once ─────────────

// TestReleaseOneSendsWhatABaseProcessOpenedAtOnce: while release 1 holds the publisher and a base
// process serves, a /model command that a person sends through the base reaches its session on time,
// sent by release 1 under the message's own key, and so does a carried attempt that a killed base
// process left with no intent. Each is published once.
//
// If this test fails because it is brittle, delete it.
func TestReleaseOneSendsWhatABaseProcessOpenedAtOnce(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	carried := strandReleaseOneCarried(t, roll, "RHB")
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t)
	s := releaseOneSessionID()
	command := releaseOneDirectMessage(t, base, s, "/model opus", "steer", nil)
	for post, session := range map[string]string{command: s, carried.pending: carried.sessions[0]} {
		within := releaseOneOnTime
		if post == carried.pending {
			within = releaseOneRelayWait
		}
		if send := requireReleaseOneDeliveredOnce(t, roll, post, session, within, "what a base process opened"); send.sender != releaseOneHeadSender || send.key != post+":steer" {
			t.Errorf("the %s build sent %s under %s, want release 1 under the message's key", send.sender, post, send.key)
		}
	}
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the sends")
	requireReleaseOneKeysOnce(t, roll, command, "the base's command")
	requireReleaseOneKeysOnce(t, roll, carried.pending, "the carried attempt")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestABaseMessageRetryOfAMovedPostIsPublishedOnceUnderOneKey: a base message Retry of a carried
// message publishes once under the message's key, and no build publishes the attempt under the
// mention's key; a release-1 Retry, in the same mode, of a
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
	s := releaseOneSessionID()
	carried := releaseOneDirectMessage(t, base, s, "A carried message the base retries.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, carried, s, releaseOneOnTime, "the carried message")
	count := len(roll.listener.sendsOf(carried, ""))
	requireReleaseOneStatus(t, "the base's message Retry of "+carried, releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+carried+"/deliveries",
		map[string]any{"delivery": "steer"}, asReleaseOnePerson()), http.StatusCreated)
	requireReleaseOneRetryOnce(t, roll, carried, count, "", carried+":steer", "the base's message Retry")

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
	count = len(roll.listener.sendsOf(taken, ""))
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
// moved issue post is found by its words,
// no reader's search finds the moved direct message by words or by meaning, at the present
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
	// Search finds no direct post, as it finds no direct message at the base: under no reader, by
	// its words or by meaning, at the present or at a cut.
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
// running. In each phase each post's blocks and references are written once in effect, neither has
// a comment_block window, no (message, X) queue row exists, and the base has deleted none of their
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
	awaitReleaseOneDrained(t, roll.database, "the base to index the cited post", "comment", cited)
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
		awaitReleaseOneIndexed(t, roll.database, fmt.Sprintf("the %s build to drain phase %d", drainer, phase+1), "comment", moved, reply)
		requireReleaseOneIndexedOnce(t, roll.database, fmt.Sprintf("phase %d", phase+1), moved, reply)
		for _, post := range []string{moved, reply} {
			if windows := releaseOneWindows(t, roll.database, "comment", post); len(windows) != 0 {
				t.Errorf("phase %d: the direct post %s holds the windows %+v, want none", phase+1, post, windows)
			}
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
// once it holds the outbox. A release-1 Retry of it fares as the one on an issue, whose
// owner key the base reads none of, except that release 1 settles that attempt failed with no
// receipt, a carried post with no owner having no owner to append one on, so the row reads the
// attempt's own row; and a later notice, of the base's own role message on an issue, is settled
// by the base. With the record of that second copy's end put back past its 73 hours while the base
// holds the outbox, beside a message-kind record as old, the base's prune deletes the message-kind
// record and the comment-kind record survives; release 1 still settles the attempt, and its prune
// then deletes the comment-kind record.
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
	releaseOneExec(t, roll.database, "write a message-kind record of the end of "+ownerless+"'s copy, for the base's prune to delete", `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
		values ($1, $2, 'message', $3::uuid, false) on conflict do nothing`, aged.envelope, role, ownerless)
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
		t.Errorf("the comment-kind record of the end of release 1's copy of %s is gone with the message-kind one past 73 hours: the base pruned it (%s)",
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

type releaseOneIntent struct {
	ID      string `json:"id"`
	Kind    string `json:"post_kind"`
	Attempt int    `json:"attempt"`
	State   string `json:"state"`
	Key     string `json:"dedupe_id"`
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
