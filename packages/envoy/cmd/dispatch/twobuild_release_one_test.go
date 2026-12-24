//go:build twobuild_release_one

// The base's senders, readers and publisher must run on the shared database: frozen predicates
// cannot prove how the earlier binary handles release 1's rows. Each top-level test runs alone
// through its dispatch_twobuild_release_one_<snake_case_name>_test Bazel target.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneUpdate has each row that records a half of packages/contracts/fixtures/no_route_answers.json
// rewrite that half from the answers it reads: TestTheBaseAnswersNoRouteAtEachNewPath the base's,
// before its assertions run, and TestTheHeadsDirectReplyAnswersAreTheFixture the head's, once its
// assertions pass.
var releaseOneUpdate = flag.Bool("update", false, "rewrite each row's half of packages/contracts/fixtures/no_route_answers.json from the answers it reads")

// releaseOneOnTime is how soon a delivery a row calls on time reaches the listener after its write
// answers: a relay pass follows the commit within a second, and a held hold's standby takes over
// within a few.
const releaseOneOnTime = 15 * time.Second

// seedReleaseOnePosts writes, through p, a process of the earlier build serving the lane's
// database alone, an issue message, a direct message, a reply to it and a broadcast: posts with
// deliveries owed, which seedThroughTheEarlierBuild leaves out of every two-build lane, so every
// release-one row runs over moved posts whose attempts the copy carries. p delivers through a
// listener that refuses every send (releaseOneLane), so each attempt is left as that build leaves
// an attempt it could not send.
func seedReleaseOnePosts(t *testing.T, p *dispatchProcess) {
	t.Helper()
	key, _ := p.createIssueIn(t, seedProject, "The release-one seed", "# Spec\n\nThe moved posts' issue.\n")
	issueMessage := releaseOneIssueMessage(t, p, key, "A seeded issue message for the moved thread.", "session:"+seedCommenter, nil)
	direct := releaseOneDirectMessage(t, p, seedCommenter, "A seeded direct message.", "steer", nil)
	releaseOneDirectMessage(t, p, seedCommenter, "A seeded reply in the direct conversation.", "steer", &direct)
	releaseOneBroadcast(t, p, "A seeded broadcast.", seedCommenter, seedAsker)
	t.Logf("the release-one seed wrote issue message %s and direct conversation %s on %s", issueMessage, direct, key)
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

// requireReleaseOneDeliveredOnce fails the test unless the listener stood exactly one stored send
// of post to session, and no send of it failed, within within.
func requireReleaseOneDeliveredOnce(t *testing.T, roll *releaseOneRoll, post, session string, within time.Duration, what string) releaseOneSend {
	t.Helper()
	began := time.Now()
	stored := testwait.Until(t, what+": the listener to store one send of "+post+" to "+session, func() ([]releaseOneSend, bool) {
		var stored []releaseOneSend
		for _, send := range roll.listener.sendsOf(post, "") {
			if send.target == session && !send.duplicate && !send.kept {
				stored = append(stored, send)
			}
		}
		if len(stored) > 1 {
			t.Fatalf("%s: the listener stored %d sends of %s to %s, want one: %+v", what, len(stored), post, session, roll.listener.sendsOf(post, ""))
		}
		return stored, len(stored) == 1
	})
	if took := time.Since(began); took > within {
		t.Fatalf("%s: the listener stored the send of %s to %s after %v, want within %v", what, post, session, took, within)
	}
	return stored[0]
}

// awaitReleaseOneClaimsLapsed waits until no attempt or intent of the posts holds a claim younger
// than model.DeliveryClaimLapse, as the database's clock reads it: from then on a sweep may take an
// attempt whose claimant went away.
func awaitReleaseOneClaimsLapsed(t *testing.T, database *store.Store, what string, posts ...string) {
	t.Helper()
	testwait.Until(t, what+": the claims on the posts' attempts and intents to lapse", func() (int, bool) {
		held := releaseOneCount(t, database, "count the claims not lapsed yet", `
			select (select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and claimed_at > now() - make_interval(secs => $2))
			     + (select count(*) from message_deliveries where message_id = any($1::uuid[]) and claimed_at > now() - make_interval(secs => $2))
			     + (select count(*) from delivery_intents where post_id = any($1::uuid[]) and claimed_at > now() - make_interval(secs => $2))`,
			posts, model.DeliveryClaimLapse.Seconds())
		return held, held == 0
	})
}

// requireReleaseOneNoFailedAttempt fails the test naming each attempt of the posts that reads
// failed.
func requireReleaseOneNoFailedAttempt(t *testing.T, database *store.Store, what string, posts ...string) {
	t.Helper()
	for _, post := range posts {
		for _, attempt := range releaseOneAttempts(t, database, post) {
			if attempt.State == "failed" {
				t.Errorf("%s: attempt %d of %s to %s reads failed: %v", what, attempt.Attempt, post, attempt.Target, attempt.Error)
			}
		}
	}
}

// releaseOneSideQuestion is the post the Rewrite of ask sent its writer, once it is written.
func releaseOneSideQuestion(t *testing.T, database *store.Store, ask string) string {
	t.Helper()
	return testwait.Until(t, "the Rewrite of "+ask+" to write its side question", func() (string, bool) {
		ids := releaseOneStrings(t, database, "read the side question of "+ask,
			`select question_comment::text from ask_rewrites where ask_id = $1::uuid and question_comment is not null`, ask)
		if len(ids) == 0 {
			return "", false
		}
		return ids[0], true
	})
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

// ───── (1) the base fails and doubles no release-1 post ────────────────────

// releaseOneBaseHolds is the start of row (1)'s two parts: a base process holding the publisher,
// release 1 beside it, and release 1's direct post to S, broadcast copies to S and another session,
// and Ask Rewrite side question to the writer, all written while the base holds the publisher.
type releaseOneBaseHolds struct {
	base, head       *dispatchProcess
	issue, s, other  string
	direct, question string
	copies           map[string]string
	posts            []string
}

func startReleaseOneBaseHolds(t *testing.T, roll *releaseOneRoll) releaseOneBaseHolds {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	held := releaseOneBaseHolds{base: roll.startBase(t)}
	awaitReleaseOnePublisher(t, held.base, "the base")
	held.head = roll.startHead(t)
	held.issue = roll.makeIssue(t, held.base, "RBF")
	held.s, held.other = releaseOneSessionID(), releaseOneSessionID()
	held.direct = releaseOneDirectPost(t, held.head, held.s, "A release-1 direct post the base must leave alone.", "steer", nil)
	_, held.copies = releaseOneBroadcast(t, held.head, "A release-1 broadcast the base must leave alone.", held.s, held.other)
	ask := releaseOneWriterAsk(t, held.head, held.issue, "Should the store keep the drafts for a week?")
	releaseOneRewrite(t, held.head, ask)
	held.question = releaseOneSideQuestion(t, roll.database, ask)
	held.posts = []string{held.direct, held.copies[held.s], held.copies[held.other], held.question}
	return held
}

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

// TestTheBaseDoublesNoReleaseOnePostOnceReleaseOneHoldsThePublisherAndAfterARollback: release 1
// writes a direct post, a broadcast copy and an Ask Rewrite side question while a base process
// holds the publisher; once a release-1 process holds the publisher, each release-1 post is
// delivered once and none reads failed. Then, after a rollback to the base alone, the base sends no
// release-1 post again, logs no error over them, and delivers its own direct message once and on
// time.
func TestTheBaseDoublesNoReleaseOnePostOnceReleaseOneHoldsThePublisherAndAfterARollback(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	held := startReleaseOneBaseHolds(t, roll)
	s, posts := held.s, held.posts

	stop(t, held.base)
	awaitReleaseOnePublisher(t, held.head, "release 1")
	for target, post := range map[string]string{s: held.direct, held.other: held.copies[held.other]} {
		requireReleaseOneDeliveredOnce(t, roll, post, target, releaseOneRelayWait, "release 1's own post")
	}
	requireReleaseOneDeliveredOnce(t, roll, held.copies[s], s, releaseOneRelayWait, "release 1's broadcast copy")
	requireReleaseOneDeliveredOnce(t, roll, held.question, releaseOneWriter, releaseOneRelayWait, "release 1's side question")
	requireReleaseOneNoFailedAttempt(t, roll.database, "once release 1 held the publisher", posts...)

	sentBefore := len(roll.listener.sends())
	stop(t, held.head)
	rolledBack := roll.startBase(t)
	awaitReleaseOnePublisher(t, rolledBack, "the base after the rollback")
	again := releaseOneDirectMessage(t, rolledBack, s, "The base's direct message after the rollback.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, again, s, releaseOneOnTime, "the base's direct message after the rollback")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the base's sweeps after the rollback")
	for _, send := range roll.listener.sends()[sentBefore:] {
		if slices.Contains(posts, send.post()) {
			t.Errorf("after the rollback the base sent release-1 post %s again: %+v", send.post(), send)
		}
	}
	requireReleaseOneNoFailedAttempt(t, roll.database, "after the rollback", posts...)
	if lines := releaseOneErrorLines(rolledBack, posts...); len(lines) > 0 {
		t.Errorf("after the rollback the base logged errors over release 1's posts:\n%s", strings.Join(lines, "\n"))
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (2) a base write after the migration shows at once on release 1 ─────

// releaseOneStop answers the Stop a process sends session on its control subject, as the
// session's host does, naming each of withdrawn as withdrawn, until the test ends.
func releaseOneStop(t *testing.T, roll *releaseOneRoll, session string, withdrawn ...string) {
	t.Helper()
	nc := testnats.Connect(t, roll.nats)
	answer, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": withdrawn})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nc.Subscribe(contracts.AgentStreamControlSubject(session), func(msg *natsgo.Msg) {
		_ = msg.Respond(answer)
	}); err != nil {
		t.Fatalf("subscribe to %s's control subject: %v", session, err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush the Stop's subscription: %v", err)
	}
}

// releaseOneComment is the comment id as p's comment route reads it for the person.
func releaseOneComment(t *testing.T, p *dispatchProcess, id string) map[string]any {
	t.Helper()
	answer := requireReleaseOneStatus(t, "read comment "+id, releaseOneCall(t, p, http.MethodGet, "/api/v1/comments/"+id, nil, asReleaseOnePerson()), http.StatusOK)
	var read map[string]any
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode comment %s: %v", id, err)
	}
	if comment, ok := read["comment"].(map[string]any); ok {
		return comment
	}
	return read
}

// requireReleaseOneKeysOnce fails the test unless the session subjects took each key of post's
// sends once, duplicates counted.
func requireReleaseOneKeysOnce(t *testing.T, roll *releaseOneRoll, post, what string) {
	t.Helper()
	keys := roll.listener.keysOf(post)
	if len(keys) == 0 {
		t.Errorf("%s: post %s was never delivered", what, post)
	}
	for key, count := range keys {
		if count != 1 {
			t.Errorf("%s: the session subjects took %d publishes of %s under %s, want one", what, count, post, key)
		}
	}
}

// TestABaseWriteAfterTheMigrationShowsAtOnceOnReleaseOne: the base writes, edits, deletes,
// dismisses, sends, answers and withdraws messages after release 1's migrations, and one write
// lands between the trigger migrations and the copy, on a message the copy has not reached yet.
// Each shows on release 1 at once, its read right after the base's write answered, and each is
// delivered once, counted by key on the session subjects, duplicates included, since the stream's
// 72 h duplicate window would hide a second delivery from the host.
func TestABaseWriteAfterTheMigrationShowsAtOnceOnReleaseOne(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	issue := roll.makeIssue(t, base, "RBW")
	s := releaseOneSessionID()
	early := releaseOneIssueMessage(t, base, issue, "A message the copy has not reached yet.", "", nil)
	if err := roll.database.MigrateThrough(testwait.Context(t), releaseOneArmMigration); err != nil {
		t.Fatalf("migrate through the mirror's arm: %v", err)
	}
	requireReleaseOneStatus(t, "the base's edit between the triggers and the copy",
		releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+early, map[string]any{"body": "Edited between the triggers and the copy."}, asReleaseOnePerson()),
		http.StatusOK)
	head := roll.startHead(t)
	if body := releaseOneComment(t, head, early)["body"]; body != "Edited between the triggers and the copy." {
		t.Errorf("release 1 reads the message the base edited between the triggers and the copy as %q", body)
	}

	sent := releaseOneDirectMessage(t, base, s, "The base's direct message after the migrations.", "steer", nil)
	if comment := releaseOneComment(t, head, sent); comment["body"] != "The base's direct message after the migrations." {
		t.Errorf("release 1 does not read the base's new direct message at once: %v", comment)
	}
	requireReleaseOneStatus(t, "the base's edit", releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+early,
		map[string]any{"body": "Edited after the migrations."}, asReleaseOnePerson()), http.StatusOK)
	if body := releaseOneComment(t, head, early)["body"]; body != "Edited after the migrations." {
		t.Errorf("release 1 reads the base's edit as %q", body)
	}
	deleted := releaseOneIssueMessage(t, base, issue, "A message the base deletes.", "", nil)
	requireReleaseOneStatus(t, "the base's delete", releaseOneCall(t, base, http.MethodDelete, "/api/v1/messages/"+deleted, nil, asReleaseOnePerson()), http.StatusOK)
	if comment := releaseOneComment(t, head, deleted); comment["deleted_at"] == nil {
		t.Errorf("release 1 does not read the base's delete at once: %v", comment)
	}
	requireReleaseOneDeliveredOnce(t, roll, sent, s, releaseOneOnTime, "the base's direct message")
	answered := releaseOneID(t, "S answers the base's message on the base", releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+sent+"/reply",
		releaseOneSessionAnswer(s, "S answers the base's message.", 1), agentBearer()), http.StatusCreated)
	if attempts := releaseOneAttempts(t, roll.database, sent); len(attempts) == 0 || attempts[0].Reply == nil {
		t.Errorf("release 1 does not read S's answer on the base as the attempt's reply at once: %+v", attempts)
	}
	// The base's dismissal names what the page drew in the thread: its newest session reply and
	// the replies it drew as unread (planMessageMark in api/v2_me.go at the base pin).
	requireReleaseOneStatus(t, "alice dismisses the direct thread on the base", releaseOneCall(t, base, http.MethodPatch, "/api/v2/me/marks/message/"+sent,
		map[string]any{"dismissed": true, "newest_reply": answered, "unread_replies": []string{answered}}, asReleaseOnePerson()), http.StatusOK)
	if releaseOneCount(t, roll.database, "read the comment side of the dismissal",
		`select count(*) from user_agent_comment_thread_dismissed where login = $1 and comment_id = $2::uuid`, dispatchTestLogin, sent) != 1 {
		t.Errorf("release 1 does not hold the base's dismissal of %s at once", sent)
	}

	withdrawn := releaseOneDirectMessage(t, base, s, "A message S withdraws at a Stop.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, withdrawn, s, releaseOneOnTime, "the message S withdraws")
	releaseOneStop(t, roll, s, withdrawn)
	requireReleaseOneStatus(t, "alice's Stop on the base", releaseOneCall(t, base, http.MethodPost, "/api/v2/agents/"+s+"/interrupts",
		map[string]any{"turn_id": "turn-1"}, asReleaseOnePerson()), http.StatusOK)
	if releaseOneCount(t, roll.database, "read the withdrawal on the comment side",
		`select count(*) from comment_deliveries where comment_id = $1::uuid and withdrawn_at is not null`, withdrawn) != 1 {
		t.Errorf("release 1 does not read the base's withdrawal of %s at once", withdrawn)
	}

	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the base's writes")
	for _, post := range []string{sent, withdrawn} {
		requireReleaseOneKeysOnce(t, roll, post, "a base write after the migrations")
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (2c) a base delivery is not held behind a release-1 intent in back-off ─

// TestABaseDeliveryIsNotHeldBehindAReleaseOneIntentInBackOff: a release-1 intent to S in back-off,
// its attempt aged past the claim lapse, then a base post to S: the base delivers its post on time,
// and neither sends nor fails the release-1 attempt.
func TestABaseDeliveryIsNotHeldBehindAReleaseOneIntentInBackOff(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	s := releaseOneSessionID()
	stopFailing := roll.listener.failSends(func(sender, _ string) bool { return sender == releaseOneHeadSender })
	post := releaseOneDirectPost(t, head, s, "A release-1 post whose sends the listener turns away.", "steer", nil)
	testwait.Until(t, "release 1's intent to back off after a failed try", func() (string, bool) {
		var tries int
		var later bool
		releaseOneScan(t, roll.database, "read the intent's back-off", `
			select coalesce(max(attempt_count), 0), coalesce(bool_or(next_attempt_at > now()), false)
			from delivery_intents where post_id = $1::uuid and state = 'pending'`, []any{post}, &tries, &later)
		return fmt.Sprintf("tries=%d backed_off=%v", tries, later), tries > 0 && later
	})
	stop(t, head)
	stopFailing()
	ageReleaseOneAttempts(t, roll.database, post)
	releaseOneExec(t, roll.database, "keep the intent in back-off", `
		update delivery_intents set next_attempt_at = now() + interval '1 hour' where post_id = $1::uuid and state = 'pending'`, post)

	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	sent := releaseOneDirectMessage(t, base, s, "The base's post behind the release-1 intent.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, sent, s, releaseOneOnTime, "the base's post behind the release-1 intent")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the base's sweeps behind the release-1 intent")
	if sends := roll.listener.sendsOf(post, releaseOneBaseSender); len(sends) > 0 {
		t.Errorf("the base sent release 1's post: %+v", sends)
	}
	requireReleaseOneNoFailedAttempt(t, roll.database, "with the base holding the publisher", post)
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (2b) the base relays a release-1 reply in a moved issue thread once ──

// TestTheBaseRelaysAReleaseOneReplyInAMovedIssueThreadOnce: release 1 posts a reply in a moved
// issue thread that mentions the claimant; while the base holds the publisher it relays it once,
// and a later base event reaches the session on time, so no copy is held behind a skipped intent.
func TestTheBaseRelaysAReleaseOneReplyInAMovedIssueThreadOnce(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	issue := roll.makeIssue(t, base, "RBR")
	claimant := releaseOneSessionID()
	root := releaseOneIssueMessage(t, base, issue, "The moved issue thread's root, to the claimant.", "session:"+claimant, nil)
	requireReleaseOneDeliveredOnce(t, roll, root, claimant, releaseOneOnTime, "the moved thread's root")
	if !releaseOneMovedPost(t, roll.database, root) {
		t.Fatalf("the base's issue message %s has no comment twin: the mirror carried nothing", root)
	}
	reply := releaseOneID(t, "release 1's reply in the moved thread", releaseOneCall(t, head, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Release 1's reply in the moved thread.", "reply_to": root, "mentions": []map[string]string{{"target": "session:" + claimant}}},
		asReleaseOnePerson()), http.StatusCreated)
	requireReleaseOneDeliveredOnce(t, roll, reply, claimant, releaseOneRelayWait, "release 1's reply, the base holding the publisher")
	later := releaseOneMention(t, base, issue, "A later base event for the claimant.", "session:"+claimant)
	requireReleaseOneDeliveredOnce(t, roll, later, claimant, releaseOneOnTime, "the later base event")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the moved thread's sends")
	requireReleaseOneKeysOnce(t, roll, reply, "release 1's reply in the moved thread")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (3) a carried pending attempt is sent once under its message key ─────

type releaseOneCarried struct {
	shapes   storetest.MessageShapes
	sessions [3]string
	role     string
	issue    string
	pending  string
	stranded string
	// strandedTo is the session the stranded attempt is to.
	strandedTo string
}

// seedReleaseOneCarried writes releaseOneCarried but its stranded attempt on roll's database, which
// the base alone has migrated, and leaves no process running: the shapes are written with no
// process serving, so no relay takes their attempts before the row's own processes start, and the
// pending attempt is left with no intent.
func seedReleaseOneCarried(t *testing.T, roll *releaseOneRoll, prefix string) releaseOneCarried {
	t.Helper()
	base := roll.startBase(t)
	carried := releaseOneCarried{
		issue:    roll.makeIssue(t, base, prefix),
		sessions: [3]string{releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID()},
		role:     "r-" + strings.ToLower(prefix), strandedTo: releaseOneSessionID(),
	}
	stop(t, base)
	carried.shapes = releaseOneShapes(t, roll.database, carried.issue, carried.sessions, carried.role)
	carried.pending = carried.shapes[storetest.ShapePendingDirect][0]
	releaseOneExec(t, roll.database, "leave the carried attempt with no intent",
		`delete from delivery_intents where post_id = $1::uuid`, carried.pending)
	return carried
}

// releaseOneLapseClaims puts the pending attempts of posts and their claims five minutes back,
// past model.DeliveryClaimLapse.
func releaseOneLapseClaims(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	releaseOneExec(t, database, "lapse the attempts' claims", `
		update message_deliveries set claimed_at = now() - interval '5 minutes', created_at = created_at - interval '5 minutes'
		where message_id = any($1::uuid[]) and state = 'pending'`, posts)
}

// strandReleaseOneCarried is seedReleaseOneCarried with its stranded attempt: a base message whose
// send a killed base process left claimed, its claim put back past the lapse.
func strandReleaseOneCarried(t *testing.T, roll *releaseOneRoll, prefix string) releaseOneCarried {
	t.Helper()
	carried := seedReleaseOneCarried(t, roll, prefix)
	hold := roll.listener.hold(func(sender, _ string) bool { return sender == releaseOneBaseSender })
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	carried.stranded = releaseOneDirectMessage(t, base, carried.strandedTo, "A base message whose send a kill strands.", "steer", nil)
	roll.listener.awaitArrival(t, releaseOneRelayWait, "the base's send to strand", func(a releaseOneArrival) bool {
		return a.sender == releaseOneBaseSender && strings.HasPrefix(a.key, carried.stranded)
	})
	killReleaseOneProcess(t, base)
	hold.Release()
	releaseOneLapseClaims(t, roll.database, carried.pending, carried.stranded)
	return carried
}

func TestACarriedPendingAttemptIsSentOnceUnderItsMessageKeyWhileTheBaseLives(t *testing.T) {
	t.Parallel()
	testCarriedPendingAttemptIsSentOnceUnderItsMessageKey(t, true)
}

func TestACarriedPendingAttemptIsSentOnceUnderItsMessageKeyAfterTheBaseStops(t *testing.T) {
	t.Parallel()
	testCarriedPendingAttemptIsSentOnceUnderItsMessageKey(t, false)
}

func testCarriedPendingAttemptIsSentOnceUnderItsMessageKey(t *testing.T, baseLive bool) {
	t.Helper()
	var readings releaseOneOwnerlessReadings
	t.Run("roll", func(t *testing.T) {
		roll := newReleaseOneRoll(t, false)
		defer roll.logActions(t)
		readings.readRoll(t, roll.database)
		dispatchSlots.reserve(t, 2)
		carried := strandReleaseOneCarried(t, roll, "RCP")
		want := map[string]string{carried.pending: carried.sessions[0], carried.stranded: carried.strandedTo}
		sender := releaseOneHeadSender
		var base *dispatchProcess
		if baseLive {
			base = roll.startBase(t)
			awaitReleaseOnePublisher(t, base, "the base")
			sender = releaseOneBaseSender
		}
		head := roll.startHead(t)
		if !baseLive {
			awaitReleaseOnePublisher(t, head, "release 1")
		}
		for post, session := range want {
			send := requireReleaseOneDeliveredOnce(t, roll, post, session, releaseOneRelayWait, "the carried attempt")
			if send.key != post+":steer" || send.sender != sender {
				t.Errorf("the carried attempt of %s was sent by %s under %s, want %s under %s:steer", post, send.sender, send.key, sender, post)
			}
			if !baseLive {
				frame, _ := decodeReleaseOneFrame(t, send)
				if !strings.HasPrefix(frame.Event.Type, "comment.") {
					t.Errorf("release 1 sent the carried attempt of %s as a %s frame, want comment.*", post, frame.Event.Type)
				}
			}
		}
		releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the carried attempts' sends")
		for post := range want {
			requireReleaseOneKeysOnce(t, roll, post, "the carried attempt")
		}
		if base != nil {
			// The guard answers no by-id comment route of a direct post, and the base's comment
			// Retry of a carried issue message finds no comment of its own; neither writes a row of
			// the post.
			for _, leg := range []struct {
				post, what string
				status     int
				code       string
			}{
				{carried.pending, "the carried direct post", http.StatusForbidden, "THREAD_FORBIDDEN"},
				{carried.shapes[storetest.ShapeIssueMessage][0], "the carried issue message", http.StatusNotFound, ""},
			} {
				before := releaseOnePostRows(t, roll.database, leg.post)
				retry := releaseOneCall(t, base, http.MethodPost, "/api/v1/comments/"+leg.post+"/deliveries",
					map[string]any{"delivery": "steer", "target": "session:" + carried.sessions[0]}, asReleaseOnePerson())
				if retry.status != leg.status || (leg.code != "" && retry.code() != leg.code) {
					t.Errorf("a base tab's comment Retry of %s answered %s, want %d %s", leg.what, retry, leg.status, leg.code)
				}
				if after := releaseOnePostRows(t, roll.database, leg.post); after != before {
					t.Errorf("a base tab's comment Retry of %s changed its rows:\nbefore:\n%s\nafter:\n%s", leg.what, before, after)
				}
			}
		}
	})
	readings.require(t, 1)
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
	retried := carried.shapes[storetest.ShapeDirectFollowUp][0]
	s := releaseOneSessionID()
	hold := roll.listener.hold(func(sender, _ string) bool { return sender == releaseOneHeadSender })
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	post := releaseOneDirectPost(t, head, s, "A release-1 post whose send a kill cuts short.", "steer", nil)
	requireReleaseOneStatus(t, "release 1's retry of the carried post", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+retried+"/deliveries",
		map[string]any{"delivery": "steer", "target": "session:" + carried.sessions[0]}, asReleaseOnePerson()), http.StatusCreated)
	t.Logf("the direct post is %s, the retried carried post %s, the carried attempt's post %s", post, retried, carried.pending)
	for _, of := range []string{post, retried, carried.pending} {
		roll.listener.awaitArrival(t, releaseOneRelayWait, "release 1's send of "+of, func(a releaseOneArrival) bool {
			return a.sender == releaseOneHeadSender && strings.HasPrefix(a.key, of)
		})
	}
	killReleaseOneProcess(t, head)
	hold.Release()
	ageReleaseOneAttempts(t, roll.database, post, retried, carried.pending)

	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base after the rollback")
	awaitReleaseOneClaimsLapsed(t, roll.database, "the killed head's claims", post, retried, carried.pending)
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the base alone's sweeps after the killed head's claims lapsed")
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
	head = roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1 again")
	requireReleaseOneDeliveredOnce(t, roll, post, s, releaseOneRelayWait, "the killed head's direct post")
	requireReleaseOneDeliveredOnce(t, roll, carried.pending, carried.sessions[0], releaseOneRelayWait, "the carried attempt")
	roll.listener.awaitSends(t, retried, 1, releaseOneRelayWait, "the killed head's retry")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the killed head's sends were finished")
	for _, of := range []string{post, retried, carried.pending} {
		requireReleaseOneKeysOnce(t, roll, of, "a killed head's send finished after the rollback")
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (20) a base message Retry of a moved post is published once ──────────

// releaseOneSendsSince is every send of post the listener answered after the first count of them.
func releaseOneSendsSince(roll *releaseOneRoll, post string, count int) []releaseOneSend {
	sends := roll.listener.sendsOf(post, "")
	if len(sends) <= count {
		return nil
	}
	return sends[count:]
}

// requireReleaseOneRetryOnce fails the test unless, past the first count sends of post, exactly
// one send was stored, by sender where it is set, and every send was under the one key want.
func requireReleaseOneRetryOnce(t *testing.T, roll *releaseOneRoll, post string, count int, sender, want, what string) {
	t.Helper()
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, what)
	sends := releaseOneSendsSince(roll, post, count)
	stored := 0
	for _, send := range sends {
		if send.key != want {
			t.Errorf("%s: %s was published under %s, not %s alone: %+v", what, post, send.key, want, sends)
		}
		if sender != "" && send.sender != sender {
			t.Errorf("%s: the %s build published %s, want the %s build alone", what, send.sender, post, sender)
		}
		if !send.duplicate {
			stored++
		}
	}
	if len(sends) == 0 || stored > 1 {
		t.Errorf("%s: %d publishes of %s (%d stored), want one: %+v", what, len(sends), post, stored, sends)
	}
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

// ───── (26) an intent past its bound is failed and never sent ───────────────

// TestAnIntentPastItsBoundIsFailedAndNeverSent: a base message intent untried past its bound,
// written as the base's writer leaves one, is recorded failed with no publish by the base; and a
// release-1 intent the base leaves alone, untried past the bound (model.IntentMaxRetryAge), the base
// never fails and never sends, and release 1 settles it failed with no send, counted on the session
// subjects. The guard's base bounds an untried intent by its send window
// (contracts.DeliveryDuplicateWindow), longer than model.IntentMaxRetryAge, so the base's intent is
// written past that window, which is past the bound of either build.
func TestAnIntentPastItsBoundIsFailedAndNeverSent(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	s := releaseOneSessionID()
	post := releaseOneDirectPost(t, head, s, "A release-1 post past its intent's bound.", "steer", nil)
	releaseOneExec(t, roll.database, "put release 1's untried intent past its bound", `
		update delivery_intents set created_at = now() - make_interval(secs => $2) - interval '1 hour', claimed_at = null,
		       first_tried_at = null, attempt_count = 0, next_attempt_at = now()
		where post_id = $1::uuid and state = 'pending'`, post, releaseOneBound.Seconds())
	ageReleaseOneAttempts(t, roll.database, post)

	var message string
	baseAge := contracts.DeliveryDuplicateWindow.Seconds()
	releaseOneScan(t, roll.database, "write a base message whose intent is past its bound", `
		with written as (
			insert into messages (author, body, target, created_at)
			values ('{"kind":"user","id":"alice"}', 'A base message past its intent''s bound.', 'session:' || $1, now() - make_interval(secs => $2) - interval '1 hour')
			returning id
		), attempt as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, created_at)
			select id, 1, 'steer', $1, 'pending', '{"kind":"user","id":"alice"}', now() - make_interval(secs => $2) - interval '1 hour' from written
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, created_at, next_attempt_at)
		select 'message', id, 'session:' || $1, 1, $1, 'direct', 'steer', id::text || ':steer', now() - make_interval(secs => $2) - interval '1 hour', now()
		from written returning post_id::text`, []any{s, baseAge}, &message)

	failed := testwait.Until(t, "the base to record its intent past the bound failed", func() (string, bool) {
		var state string
		releaseOneScan(t, roll.database, "read the base intent", `select state from delivery_intents where post_id = $1::uuid`, []any{message}, &state)
		return state, state == "failed"
	})
	t.Logf("the base's intent past its bound settled %s", failed)
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the base failed its intent past the bound")
	if sends := roll.listener.sendsOf(message, ""); len(sends) > 0 {
		t.Errorf("the base published its intent past the bound: %+v", sends)
	}
	if sends := roll.listener.sendsOf(post, ""); len(sends) > 0 {
		t.Errorf("the base sent release 1's intent past the bound: %+v", sends)
	}
	requireReleaseOneNoFailedAttempt(t, roll.database, "the base serving", post)

	stop(t, base)
	awaitReleaseOnePublisher(t, head, "release 1")
	testwait.Until(t, "release 1 to settle its intent past the bound failed", func() (string, bool) {
		attempts := releaseOneAttempts(t, roll.database, post)
		intents := releaseOneStrings(t, roll.database, "read the intent past the bound", `
			select state || ' tries=' || attempt_count || ' next=' || coalesce(next_attempt_at::text, '') || ' claimed=' || coalesce(claimed_at::text, '') || ' created=' || created_at::text
			from delivery_intents where post_id = $1::uuid`, post)
		return fmt.Sprintf("attempts %+v, intents %v", attempts, intents), slices.ContainsFunc(attempts, func(a releaseOneAttempt) bool { return a.Attempt == 1 && a.State == "failed" })
	})
	if sends := roll.listener.sendsOf(post, ""); len(sends) > 0 {
		t.Errorf("release 1 sent its intent past the bound: %+v", sends)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── reads under the session rule ─────────────────────────────────────────

// releaseOneReader is a caller a row reads a post as: the person scope, an open viewer (the shared
// agent bearer naming no session), a session (that bearer naming it), or a session token (token,
// the headers a request to path presents one with).
type releaseOneReader struct {
	name    string
	header  http.Header
	session string
	token   func(t *testing.T, path string) http.Header
}

func releaseOnePersonReader() releaseOneReader {
	return releaseOneReader{name: "the person scope", header: asReleaseOnePerson()}
}

func releaseOneOpenViewer() releaseOneReader {
	return releaseOneReader{name: "an open viewer", header: agentBearer()}
}

func releaseOneSessionReader(session string) releaseOneReader {
	return releaseOneReader{name: "session " + session, header: agentBearer(), session: session}
}

// releaseOneTokenReader is session under a session token: a broker token proving session, scoped
// to project (releaseOneProjectToken), which a process started with releaseOneBrokerEnv(broker)
// checks. The credential that releaseOneSessionReader presents proves no session, and a reference read
// admits a session only where its credential proves it (refs.directPostReader).
func releaseOneTokenReader(broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, session, project string) releaseOneReader {
	return releaseOneReader{name: "session " + session + "'s token", token: func(t *testing.T, path string) http.Header {
		t.Helper()
		target, _, _ := strings.Cut(path, "?")
		return releaseOneProjectToken(t, broker, caller, session, project, http.MethodGet, target)
	}}
}

// releaseOneReadStatuses is the status p answers reader for post read by id, by an id prefix and by
// reference, by read.
func releaseOneReadStatuses(t *testing.T, p *dispatchProcess, issue, post string, reader releaseOneReader) map[string]int {
	t.Helper()
	paths := map[string]string{
		"by id":        "/api/v1/comments/" + post,
		"by prefix":    "/api/v2/comments/" + post[:13],
		"by reference": "/api/v1/references?to=dispatch://" + issue + "/comment/" + post,
	}
	statuses := map[string]int{}
	for read, path := range paths {
		header := reader.header
		switch {
		case reader.token != nil:
			header = reader.token(t, path)
		case reader.session != "":
			path = releaseOneAs(path, reader.session)
		}
		statuses[read] = releaseOneCall(t, p, http.MethodGet, path, nil, header).status
	}
	return statuses
}

// requireReleaseOneReads fails the test unless every read of post by reader answers 200 where
// admitted, and a 4xx where not.
func requireReleaseOneReads(t *testing.T, p *dispatchProcess, issue, post string, reader releaseOneReader, admitted bool, when string) {
	t.Helper()
	for read, status := range releaseOneReadStatuses(t, p, issue, post, reader) {
		switch {
		case admitted && status != http.StatusOK:
			t.Errorf("%s: %s reading %s %s answered %d, want 200", when, reader.name, post, read, status)
		case !admitted && (status < 400 || status > 499):
			t.Errorf("%s: %s reading %s %s answered %d, want a refusal", when, reader.name, post, read, status)
		}
	}
}

// ───── (9) an answer that meets a base process reaches release 1 ───────────

// releaseOneBalancer is a front that hands each connection it accepts to the next of its backends
// in turn, as a load balancer spreads load per connection: the first connection to the first
// backend, the next to the second, and so on, the last one taking every connection after.
type releaseOneBalancer struct {
	addr     string
	mu       sync.Mutex
	accepted int
}

func startReleaseOneBalancer(t *testing.T, backends ...*dispatchProcess) *releaseOneBalancer {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the balancer: %v", err)
	}
	b := &releaseOneBalancer{addr: listener.Addr().String()}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			b.mu.Lock()
			backend := backends[min(b.accepted, len(backends)-1)]
			b.accepted++
			b.mu.Unlock()
			go func() {
				defer client.Close()
				upstream, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(backend.port))
				if err != nil {
					return
				}
				defer upstream.Close()
				go func() { _, _ = io.Copy(upstream, client) }()
				_, _ = io.Copy(client, upstream)
			}()
		}
	}()
	return b
}

func (b *releaseOneBalancer) connections() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.accepted
}

// TestAnAnswerThatMeetsABaseProcessReachesReleaseOne: a plugin's answer to a direct post that first
// reaches a base process gets the no-route answer with Connection: close, and its retry, which the
// closed connection makes on a new connection, reaches release 1 and is stored once.
func TestAnAnswerThatMeetsABaseProcessReachesReleaseOne(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t)
	s := releaseOneSessionID()
	post := releaseOneDirectPost(t, head, s, "A direct post whose answer meets the base first.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, post, s, releaseOneRelayWait, "the direct post")
	balancer := startReleaseOneBalancer(t, base, head)
	client := &http.Client{Timeout: 30 * time.Second}
	answer := releaseOneSessionAnswer(s, "S answers through the balancer.", 1)
	var answers []httpAnswer
	for try := range 4 {
		request, err := http.NewRequest(http.MethodPost, "http://"+balancer.addr+"/api/v1/comments/"+post+"/direct-replies", strings.NewReader(jsonBody(t, answer)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header = agentBearer()
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("try %d of the answer through the balancer: %v", try, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		got := httpAnswer{status: response.StatusCode, header: response.Header, body: body}
		answers = append(answers, got)
		var refusal struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &refusal)
		if got.status != http.StatusNotFound || !strings.HasPrefix(refusal.Error, "no route for ") {
			break
		}
		// net/http's client takes a Connection: close out of the answer's header and reports it as
		// response.Close (shouldClose in net/http/transfer.go), so the header never holds it here.
		if !response.Close {
			t.Errorf("the base's no-route answer to try %d left the connection open: %s %v", try, got, response.Header)
		}
	}
	if len(answers) < 2 || answers[0].status != http.StatusNotFound {
		t.Errorf("the answer's first try did not meet the base's no route: %v", answers)
	}
	if last := answers[len(answers)-1]; last.status != http.StatusCreated {
		t.Errorf("the answer's retry on a new connection answered %s, want 201 from release 1", last)
	}
	if balancer.connections() < 2 {
		t.Errorf("the retry was made on the first connection: the balancer accepted %d", balancer.connections())
	}
	if replies := releaseOneCount(t, roll.database, "count the stored answers",
		`select count(*) from comments where reply_to = $1::uuid and author->>'id' = $2`, post, s); replies != 1 {
		t.Errorf("release 1 stored %d answers of S to %s, want one", replies, post)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (10) a base plugin's answer to a direct post is refused on the base ──

// releaseOneProjectToken is a broker token the stub broker answers as one scoped to project that
// proves session, acting for alice, bound to caller's key, and the headers a request presents it
// with to path: its Authorization and a fresh DPoP proof of it. Both builds refuse a token whose
// introspection names neither a person nor a service as no session's (ciphertoken's Verify).
func releaseOneProjectToken(t *testing.T, broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, session, project, method, path string) http.Header {
	t.Helper()
	token := "project-" + session
	broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: session, Person: dispatchTestLogin, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project},
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID,
		Thumbprint: caller.JKT(),
	})
	signed := caller.Signed(t, method, releaseOneBrokerOrigin+path, token)
	return http.Header{"Authorization": signed.Header.Values("Authorization"), "Dpop": signed.Header.Values("DPoP")}
}

// TestABasePluginsAnswerToADirectPostIsRefusedOnTheBase: the base release's client answers a direct
// post at the comment reply route. A base process refuses it, THREAD_FORBIDDEN under a credential
// with no project, the project-scope refusal (403 PROJECT_SCOPE) under a broker token scoped to a
// project, which a stub of the secrets broker's introspection answers for the base, and
// COMMENT_NOT_FOUND for a Define side question's id; release 1 stores it, the accepted cost of an
// older pane.
func TestABasePluginsAnswerToADirectPostIsRefusedOnTheBase(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	dispatchSlots.reserve(t, 2)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t, releaseOneBrokerEnv(t, broker))
	issue := roll.makeIssue(t, head, "RPA")
	s := releaseOneSessionID()
	post := releaseOneDirectPost(t, head, s, "A direct post a base plugin answers.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, post, s, releaseOneRelayWait, "the direct post")
	ask := releaseOneWriterAsk(t, head, issue, "Should the store keep the drafts for a week?")
	definition := releaseOneDefine(t, head, ask)

	answer := releaseOneSessionAnswer(s, "S answers on the comment reply route.", 1)
	refused := releaseOneCall(t, base, http.MethodPost, "/api/v1/comments/"+post+"/reply", answer, agentBearer())
	if refused.status != http.StatusForbidden || refused.code() != "THREAD_FORBIDDEN" {
		t.Errorf("the base answered a base plugin's answer to a direct post under a credential with no project %s, want 403 THREAD_FORBIDDEN", refused)
	}
	path := "/api/v1/comments/" + post + "/reply"
	scoped := releaseOneCall(t, base, http.MethodPost, path, answer, releaseOneProjectToken(t, broker, caller, s, roll.project, http.MethodPost, path))
	if scoped.status != http.StatusForbidden || scoped.code() != "PROJECT_SCOPE" {
		t.Errorf("the base answered a base plugin's answer to a direct post under a token scoped to project %s %s, want 403 PROJECT_SCOPE", roll.project, scoped)
	}
	defined := releaseOneCall(t, base, http.MethodPost, "/api/v1/comments/"+definition+"/reply",
		releaseOneSessionAnswer(releaseOneWriter, "The writer answers the Define side question.", 1), agentBearer())
	if defined.status != http.StatusNotFound || defined.code() != "COMMENT_NOT_FOUND" {
		t.Errorf("the base answered a base plugin's answer to a Define side question %s, want 404 COMMENT_NOT_FOUND", defined)
	}
	requireReleaseOneStatus(t, "release 1 stores the base plugin's answer", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+post+"/reply", answer, agentBearer()), http.StatusCreated)
	if attempts := releaseOneAttempts(t, roll.database, post); len(attempts) == 0 || attempts[0].Reply == nil {
		t.Errorf("release 1 did not store the base plugin's answer as the attempt's reply: %+v", attempts)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (12) the base answers no route at each new path ──────────────────────

// releaseOneNoRouteAnswer is one answer of the base the no-route fixture records: the request and
// the answer's status, its Connection header and its body.
type releaseOneNoRouteAnswer struct {
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Status     int               `json:"status"`
	Connection string            `json:"connection"`
	Body       map[string]string `json:"body"`
}

// releaseOneHeadAnswer is one answer of the head at the direct-reply route the no-route fixture
// records: what was answered, the request, and the answer's status and body, each named as the
// fixture names it (releaseOneFixtureNames).
type releaseOneHeadAnswer struct {
	What   string `json:"what"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Status int    `json:"status"`
	Body   any    `json:"body"`
}

// releaseOneNoRouteFile is packages/contracts/fixtures/no_route_answers.json, what envoy-client's
// isNoRoute and the daemon's dispatch.NoRoute and answer loop are held to: the base's no-route
// answers, which TestTheBaseAnswersNoRouteAtEachNewPath records, and the head's direct-reply
// answers, which TestTheHeadsDirectReplyAnswersAreTheFixture records.
type releaseOneNoRouteFile struct {
	Base []releaseOneNoRouteAnswer `json:"base"`
	Head []releaseOneHeadAnswer    `json:"head"`
}

// releaseOneNoRouteFixture is the fixture's path from this package's directory, the working
// directory of a go test of the package and, through //packages/contracts:all_files, of the
// Bazel target's.
const releaseOneNoRouteFixture = "../../../contracts/fixtures/no_route_answers.json"

// releaseOneFixturePost is the id the fixture names in place of each post's own, so it changes only
// when an answer does.
const releaseOneFixturePost = "00000000-0000-4000-8000-000000000000"

// releaseOneFixtureTime is the time the fixture names in place of each time an answer holds.
const releaseOneFixtureTime = "2026-01-01T00:00:00Z"

// releaseOneFixtureLock keeps the two rows that rewrite a half of the fixture from writing over each
// other's half.
var releaseOneFixtureLock sync.Mutex

// readReleaseOneFixture is the fixture as the checkout holds it, empty where none is recorded yet.
func readReleaseOneFixture(t *testing.T) releaseOneNoRouteFile {
	t.Helper()
	var file releaseOneNoRouteFile
	data, err := os.ReadFile(releaseOneNoRouteFixture)
	if errors.Is(err, fs.ErrNotExist) {
		return file
	}
	if err != nil {
		t.Fatalf("read %s: %v", releaseOneNoRouteFixture, err)
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("decode %s: %v", releaseOneNoRouteFixture, err)
	}
	return file
}

// recordReleaseOneFixture has set rewrite its row's half of the fixture, keeping the other half as
// the checkout holds it.
func recordReleaseOneFixture(t *testing.T, set func(*releaseOneNoRouteFile)) {
	t.Helper()
	releaseOneFixtureLock.Lock()
	defer releaseOneFixtureLock.Unlock()
	file := readReleaseOneFixture(t)
	set(&file)
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// A build Job keeps the test's log and not its runfiles, so the log carries what is written.
	t.Logf("recorded %s:\n%s", releaseOneNoRouteFixture, data)
	if err := os.WriteFile(releaseOneNoRouteFixture, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", releaseOneNoRouteFixture, err)
	}
}

// requireReleaseOneFixtureHalf fails the test unless run, the half of the fixture a run answered,
// is the half the fixture holds, row for row, each compared as its JSON; what names the half.
func requireReleaseOneFixtureHalf[T any](t *testing.T, what string, run, held []T) {
	t.Helper()
	if len(held) == 0 {
		t.Errorf("%s: %s records none; run the row with -update to record them", what, releaseOneNoRouteFixture)
		return
	}
	if len(run) != len(held) {
		t.Errorf("%s: the run answered %d rows, %s records %d", what, len(run), releaseOneNoRouteFixture, len(held))
	}
	for index := range min(len(run), len(held)) {
		got, err := json.Marshal(run[index])
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(held[index])
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s, row %d: the run answered %s, %s records %s", what, index, got, releaseOneNoRouteFixture, want)
		}
	}
}

// releaseOneNewPaths is each path of release 1's four new route rows, for post at version, with S
// as the session and attempt 1.
func releaseOneNewPaths(version, post, session string) []string {
	return []string{
		"/api/" + version + "/comments/" + post + "/direct-replies",
		"/api/" + version + "/agents/" + session + "/comments",
		"/api/" + version + "/comments/" + post + "/deliveries/1/state",
	}
}

// releaseOnePatternMatches reports whether the route pattern serves path: each segment equal, or a
// pattern segment {name} standing for any one segment.
func releaseOnePatternMatches(pattern, path string) bool {
	patterns, paths := strings.Split(strings.Trim(pattern, "/"), "/"), strings.Split(strings.Trim(path, "/"), "/")
	if len(patterns) != len(paths) {
		return false
	}
	for index, segment := range patterns {
		if !(strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}")) && segment != paths[index] {
			return false
		}
	}
	return true
}

// TestTheBaseAnswersNoRouteAtEachNewPath: release 1 first writes the five kinds of direct post to S
// (a post that starts a conversation, a reply in it, a broadcast copy, an Ask Rewrite side
// question, and a Define side question, by its definition's id). Each method, on each post's id,
// at /api/v1 and /api/v2 comments/{id}/direct-replies, agents/{session_id}/comments and
// comments/{id}/deliveries/{attempt}/state, on the pinned base answers 404 (NOT_FOUND at /api/v1,
// NO_ROUTE at /api/v2) with an error that starts "no route for " and Connection: close, and no
// row changes; the base's route list (GET /api/v2) holds no pattern that matches any of these
// paths under any method. The base's answers on the first post are the base half of
// packages/contracts/fixtures/no_route_answers.json: under -update, before its assertions run, the
// row rewrites that half from them, and otherwise a run whose answers differ from it fails.
func TestTheBaseAnswersNoRouteAtEachNewPath(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t)
	issue := roll.makeIssue(t, head, "RNR")
	s := releaseOneSessionID()
	root := releaseOneDirectPost(t, head, s, "The root of the five kinds.", "steer", nil)
	reply := releaseOneDirectPost(t, head, s, "A reply among the five kinds.", "steer", &root)
	_, copies := releaseOneBroadcast(t, head, "A broadcast copy among the five kinds.", s)
	ask := releaseOneWriterAsk(t, head, issue, "Should the store keep the drafts for a week?")
	releaseOneRewrite(t, head, ask)
	question := releaseOneSideQuestion(t, roll.database, ask)
	definition := releaseOneDefine(t, head, ask)
	posts := map[string]string{"root": root, "reply": reply, "copy": copies[s], "rewrite": question, "define": definition}

	quiet := releaseOneQuietTables(t, roll.database, 3*releaseOneSweep)
	var recorded []releaseOneNoRouteAnswer
	type failure struct{ what, answer string }
	var failures []failure
	for _, kind := range slices.Sorted(maps.Keys(posts)) {
		for _, version := range []string{"v1", "v2"} {
			wantCode := map[string]string{"v1": "NOT_FOUND", "v2": "NO_ROUTE"}[version]
			for _, path := range releaseOneNewPaths(version, posts[kind], s) {
				for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
					answer, closes := releaseOneCallClosing(t, base, method, path, map[string]any{}, agentBearer())
					connection := ""
					if closes {
						connection = "close"
					}
					var body map[string]string
					_ = json.Unmarshal(answer.body, &body)
					if kind == "root" {
						recorded = append(recorded, releaseOneNoRouteAnswer{
							Method: method, Path: strings.ReplaceAll(strings.ReplaceAll(path, posts[kind], releaseOneFixturePost), s, "s-fixture"),
							Status: answer.status, Connection: connection,
							Body: map[string]string{"code": body["code"], "error": strings.ReplaceAll(strings.ReplaceAll(body["error"], posts[kind], releaseOneFixturePost), s, "s-fixture"), "hint": body["hint"]},
						})
					}
					if answer.status != http.StatusNotFound || body["code"] != wantCode || !strings.HasPrefix(body["error"], "no route for ") || !closes {
						failures = append(failures, failure{fmt.Sprintf("%s %s (%s)", method, path, kind), fmt.Sprintf("%s Connection=%q", answer, connection)})
					}
				}
			}
		}
	}
	if *releaseOneUpdate {
		recordReleaseOneFixture(t, func(file *releaseOneNoRouteFile) { file.Base = recorded })
	} else {
		requireReleaseOneFixtureHalf(t, "the base's no-route answers", recorded, readReleaseOneFixture(t).Base)
	}
	for _, f := range failures {
		t.Errorf("%s answered %s, want the base's 404 no route with Connection: close", f.what, f.answer)
	}
	requireReleaseOneTablesUnchanged(t, roll.database, quiet, "the base's answers at release 1's new paths")

	index := requireReleaseOneStatus(t, "the base's route list", releaseOneCall(t, base, http.MethodGet, "/api/v2", nil, asReleaseOnePerson()), http.StatusOK)
	var routes struct {
		Items []struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		} `json:"items"`
	}
	if err := json.Unmarshal(index.body, &routes); err != nil || len(routes.Items) == 0 {
		t.Fatalf("decode the base's route list: %v: %s", err, index)
	}
	for _, route := range routes.Items {
		pattern := route.Path
		if !strings.HasPrefix(pattern, "/api/") {
			pattern = "/api/v2" + pattern
		}
		for _, path := range releaseOneNewPaths("v2", root, s) {
			if releaseOnePatternMatches(pattern, path) {
				t.Errorf("the base's route list holds %s %s, which serves %s", route.Method, route.Path, path)
			}
		}
	}
}

// ───── (c-daemon-release-1 step 1) the head's direct-reply answers are the fixture ─

// releaseOneFixtureID is the id the fixture names in place of a run's own id numbered n; an id the
// run names nowhere is numbered 255.
func releaseOneFixtureID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

var (
	// releaseOneFixtureTimeForm is a string of an answer that is a time.
	releaseOneFixtureTimeForm = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)
	// releaseOneFixtureIDForm is an id within a string of an answer.
	releaseOneFixtureIDForm = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

// releaseOneFixtureNames is value, a decoded answer, as the fixture records it, so a fixture row
// changes only when an answer does, and keeps each value's form, so a client decodes it as it
// decodes the answer: within each string each of names' keys becomes its value, the longest key
// first, and any other id releaseOneFixtureID(255); a time becomes releaseOneFixtureTime; and an
// envelope id, which the listener stand-in numbers in the order sends reach it, becomes
// "envelope-fixture".
func releaseOneFixtureNames(value any, names map[string]string) any {
	switch v := value.(type) {
	case map[string]any:
		named := make(map[string]any, len(v))
		for key, field := range v {
			if key == "envelope_id" && field != nil {
				named[key] = "envelope-fixture"
				continue
			}
			named[key] = releaseOneFixtureNames(field, names)
		}
		return named
	case []any:
		named := make([]any, len(v))
		for index, item := range v {
			named[index] = releaseOneFixtureNames(item, names)
		}
		return named
	case string:
		if releaseOneFixtureTimeForm.MatchString(v) {
			return releaseOneFixtureTime
		}
		for _, key := range slices.SortedFunc(maps.Keys(names), func(a, b string) int { return len(b) - len(a) }) {
			v = strings.ReplaceAll(v, key, names[key])
		}
		return releaseOneFixtureIDForm.ReplaceAllStringFunc(v, func(id string) string {
			if strings.HasPrefix(id, "00000000-0000-4000-8000-") {
				return id
			}
			return releaseOneFixtureID(255)
		})
	}
	return value
}

// releaseOneReply is the id and the body of the reply a direct-reply answer holds.
type releaseOneReply struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

// TestTheHeadsDirectReplyAnswersAreTheFixture (c-daemon-release-1 step 1): release 1 writes S a
// direct post and a broadcast copy, and the writer session its Ask Rewrite side question. Once each
// reached its session, that session answers it at POST /api/v2/comments/{id}/direct-replies and the
// head answers 201 with the stored reply; S's same answer to the direct post, sent again, is
// answered 200 with the first reply; and an answer to an id no comment holds is answered 404
// COMMENT_NOT_FOUND. The row requires each of those itself. Those answers, named as the fixture
// names them (releaseOneFixtureNames), are the head half of
// packages/contracts/fixtures/no_route_answers.json, which the daemon's answer loop test replays:
// under -update the row rewrites that half from them once its assertions pass, and otherwise a run
// whose answers differ from it fails.
func TestTheHeadsDirectReplyAnswersAreTheFixture(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 1)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	issue := roll.makeIssue(t, head, "RDR")
	s := releaseOneSessionID()
	direct := releaseOneDirectPost(t, head, s, "A direct post S answers.", "steer", nil)
	broadcast, copies := releaseOneBroadcast(t, head, "A broadcast whose copy S answers.", s)
	ask := releaseOneWriterAsk(t, head, issue, "Should the store keep the drafts for a week?")
	releaseOneRewrite(t, head, ask)
	question := releaseOneSideQuestion(t, roll.database, ask)
	names := map[string]string{
		direct: releaseOneFixtureID(1), copies[s]: releaseOneFixtureID(2), question: releaseOneFixtureID(3),
		broadcast: releaseOneFixtureID(4), ask: releaseOneFixtureID(5),
		s: "s-fixture", issue: "FIXTURE-1", roll.project: "FIXTURE",
	}

	var rows []releaseOneHeadAnswer
	record := func(what, path string, answer httpAnswer) {
		var body any
		if err := json.Unmarshal(answer.body, &body); err != nil {
			t.Fatalf("%s: decode the head's answer: %v: %s", what, err, answer)
		}
		rows = append(rows, releaseOneHeadAnswer{What: what, Method: http.MethodPost, Path: path, Status: answer.status, Body: body})
	}
	var first releaseOneReply
	for index, post := range []struct{ what, id, session string }{
		{"a direct post", direct, s},
		{"a broadcast copy", copies[s], s},
		{"an Ask Rewrite side question", question, releaseOneWriter},
	} {
		requireReleaseOneDeliveredOnce(t, roll, post.id, post.session, releaseOneRelayWait, post.what)
		path := "/api/v2/comments/" + post.id + "/direct-replies"
		text := "The answer to " + post.what + "."
		answer := releaseOneCall(t, head, http.MethodPost, path, releaseOneSessionAnswer(post.session, text, 1), agentBearer())
		var reply releaseOneReply
		_ = json.Unmarshal(answer.body, &reply)
		if answer.status != http.StatusCreated || reply.ID == "" || reply.Body != text {
			t.Errorf("the answer to %s: the head answered %s, want 201 with the stored reply", post.what, answer)
		}
		if reply.ID != "" {
			names[reply.ID] = releaseOneFixtureID(11 + index)
		}
		if index == 0 {
			first = reply
		}
		record("the answer to "+post.what, path, answer)
	}
	path := "/api/v2/comments/" + direct + "/direct-replies"
	repeat := releaseOneCall(t, head, http.MethodPost, path, releaseOneSessionAnswer(s, first.Body, 1), agentBearer())
	var again releaseOneReply
	_ = json.Unmarshal(repeat.body, &again)
	if repeat.status != http.StatusOK || first.ID == "" || again.ID != first.ID {
		t.Errorf("S's answer to the direct post sent again: the head answered %s, want 200 with the first reply %s", repeat, first.ID)
	}
	record("the answer to a direct post sent again", path, repeat)
	missing := uuid.NewString()
	names[missing] = releaseOneFixturePost
	path = "/api/v2/comments/" + missing + "/direct-replies"
	none := releaseOneCall(t, head, http.MethodPost, path, releaseOneSessionAnswer(s, "An answer to no comment.", 1), agentBearer())
	if none.status != http.StatusNotFound || none.code() != "COMMENT_NOT_FOUND" {
		t.Errorf("an answer to a comment that does not exist: the head answered %s, want 404 COMMENT_NOT_FOUND", none)
	}
	record("an answer to a comment that does not exist", path, none)

	for index := range rows {
		rows[index].Path = releaseOneFixtureNames(rows[index].Path, names).(string)
		rows[index].Body = releaseOneFixtureNames(rows[index].Body, names)
	}
	if *releaseOneUpdate {
		if t.Failed() {
			t.Fatalf("the head's answers fail the row, so %s keeps its head half", releaseOneNoRouteFixture)
		}
		recordReleaseOneFixture(t, func(file *releaseOneNoRouteFile) { file.Head = rows })
		return
	}
	requireReleaseOneFixtureHalf(t, "the head's direct-reply answers", rows, readReleaseOneFixture(t).Head)
}

// ───── (15) a base repeat of a release-1 keyed message write is retryable ───

// releaseOneKeyedDigest is the digest of the tables a keyed message write fills, by table.
func releaseOneKeyedDigest(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	all := releaseOneTableDigests(t, database)
	digest := map[string]string{}
	for _, table := range []string{"comments", "comment_deliveries", "comment_mentions", "broadcasts", "messages", "message_deliveries", "delivery_intents", "events"} {
		digest[table] = all[table]
	}
	return digest
}

// TestABaseRepeatOfAReleaseOneKeyedMessageWriteIsRetryable: the base process starts before release
// 1's migrations run, so the guard's catalog probe finds comments.broadcast_id added after it
// booted. A keyed write release 1 answered, repeated under the same key on the base, is answered
// 503 RECOVERY_UNREADABLE with no Idempotency-Replayed header and writes nothing, and the same key
// sent again to release 1 answers the first post: one row each for the agent message, the issue
// message and the broadcast routes (a broadcast's copies are comments, none a message), and a row
// for a broadcast that excluded every session, which the base answers as it does today.
func TestABaseRepeatOfAReleaseOneKeyedMessageWriteIsRetryable(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	issue := roll.makeIssue(t, base, "RKW")
	head := roll.startHead(t)
	s := releaseOneSessionID()
	for _, row := range []struct {
		what, path string
		body       map[string]any
	}{
		{"the agent message route", "/api/v1/agents/" + s + "/messages", map[string]any{"body": "A keyed direct message.", "delivery": "steer"}},
		{"the issue message route", "/api/v1/issues/" + issue + "/messages", map[string]any{"body": "A keyed issue message.", "target": "session:" + s, "delivery": "steer"}},
		{"the broadcast route", "/api/v1/broadcasts", map[string]any{"body": "A keyed broadcast.", "delivery": "steer", "session_ids": []string{s}}},
	} {
		t.Run(row.what, func(t *testing.T) {
			key := uuid.NewString()
			first := requireReleaseOneStatus(t, "release 1's keyed write", releaseOneCall(t, head, http.MethodPost, row.path, row.body, asReleaseOneKeyed(key)), http.StatusCreated)
			before := releaseOneKeyedDigest(t, roll.database)
			repeat := releaseOneCall(t, base, http.MethodPost, row.path, row.body, asReleaseOneKeyed(key))
			if repeat.status != http.StatusServiceUnavailable || repeat.code() != "RECOVERY_UNREADABLE" || repeat.header.Get("Idempotency-Replayed") != "" {
				t.Errorf("the base's repeat of release 1's keyed write answered %s (Idempotency-Replayed %q), want 503 RECOVERY_UNREADABLE and no replay",
					repeat, repeat.header.Get("Idempotency-Replayed"))
			}
			if after := releaseOneKeyedDigest(t, roll.database); !maps.Equal(before, after) {
				t.Errorf("the base's repeat wrote rows: before %v after %v", before, after)
			}
			again := releaseOneCall(t, head, http.MethodPost, row.path, row.body, asReleaseOneKeyed(key))
			if again.status != first.status || releaseOneAnsweredID(t, again) != releaseOneAnsweredID(t, first) {
				t.Errorf("release 1's answer to the key sent again is %s, want the first post %s", again, first)
			}
		})
	}
	t.Run("a broadcast that excluded every session", func(t *testing.T) {
		gone := releaseOneSessionID()
		roll.listener.setGone(gone, true)
		key := uuid.NewString()
		body := map[string]any{"body": "A keyed broadcast no session takes.", "delivery": "steer", "session_ids": []string{gone}}
		first := releaseOneCall(t, head, http.MethodPost, "/api/v1/broadcasts", body, asReleaseOneKeyed(key))
		repeat := releaseOneCall(t, base, http.MethodPost, "/api/v1/broadcasts", body, asReleaseOneKeyed(key))
		if repeat.status != first.status || repeat.code() != first.code() {
			t.Errorf("the base answered the repeat of a broadcast that excluded every session %s, where release 1 answered %s", repeat, first)
		}
	})
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// releaseOneAnsweredID is the id an answer names: the post's, or a broadcast's.
func releaseOneAnsweredID(t *testing.T, answer httpAnswer) string {
	t.Helper()
	var read struct {
		ID      string `json:"id"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	_ = json.Unmarshal(answer.body, &read)
	if read.ID != "" {
		return read.ID
	}
	return read.Message.ID
}

// ───── (16) release 1's direct post frames are the fixtures ─────────────────

// releaseOneFixtureFrames is release_one_direct_post_frames.json of cmd/listener, from this
// package's directory, by kind.
func releaseOneFixtureFrames(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("../listener/testdata/release_one_direct_post_frames.json")
	if err != nil {
		t.Fatalf("read the frames fixture: %v", err)
	}
	var entries []struct {
		Kind  string          `json:"kind"`
		Frame json.RawMessage `json:"frame"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("decode the frames fixture: %v", err)
	}
	frames := map[string]json.RawMessage{}
	for _, entry := range entries {
		frames[entry.Kind] = entry.Frame
	}
	return frames
}

// releaseOneMemberDiffs names each member want and got do not share, object by object: a key one
// holds and the other lacks, and a value that is an object in one and not in the other. An array's
// first entries are compared where both have one. Values are not compared, so ids, times and
// bodies are aside.
func releaseOneMemberDiffs(path string, want, got any) []string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s is %T, want an object", path, got)}
		}
		var diffs []string
		for _, key := range slices.Sorted(maps.Keys(w)) {
			value, held := g[key]
			if !held {
				diffs = append(diffs, path+"."+key+" is missing")
				continue
			}
			diffs = append(diffs, releaseOneMemberDiffs(path+"."+key, w[key], value)...)
		}
		for _, key := range slices.Sorted(maps.Keys(g)) {
			if _, held := w[key]; !held {
				diffs = append(diffs, path+"."+key+" is a member the fixture lacks")
			}
		}
		return diffs
	case []any:
		g, ok := got.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s is %T, want an array", path, got)}
		}
		if len(w) > 0 && len(g) > 0 {
			return releaseOneMemberDiffs(path+"[0]", w[0], g[0])
		}
	}
	return nil
}

// TestTheHeadsDirectPostFramesAreTheFixtures: release 1 writes to S the five kinds of direct post,
// sends the attempts of a carried direct message and of a carried broadcast copy, each written by
// the base before release 1's migrations and retried on release 1, and an issue comment that
// mentions S. Each frame read from the session subjects matches its kind's frame in
// release_one_direct_post_frames.json member for member, ids aside: event.type comment.created,
// payload.direct_session_id S, event.issue_key null, no project, only the payload keys the spec
// lists, the delivery keys attempt, mode, comment_id and target; each carried post's frame carries
// event.id 0 and event.seq 0, and the copy's its broadcast_id; the issue comment's frame has
// direct_session_id null.
func TestTheHeadsDirectPostFramesAreTheFixtures(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	fixtures := releaseOneFixtureFrames(t)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	issue := roll.makeIssue(t, base, "RFX")
	s := releaseOneSessionID()
	carried := releaseOneDirectMessage(t, base, s, "A carried direct message release 1 retries.", "steer", nil)
	broadcast, carriedCopies := releaseOneBroadcast(t, base, "A carried broadcast release 1 retries.", s)
	requireReleaseOneDeliveredOnce(t, roll, carried, s, releaseOneOnTime, "the carried direct message's first attempt")
	requireReleaseOneDeliveredOnce(t, roll, carriedCopies[s], s, releaseOneOnTime, "the carried copy's first attempt")
	stop(t, base)

	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	root := releaseOneDirectPost(t, head, s, "The frames' direct post.", "steer", nil)
	reply := releaseOneDirectPost(t, head, s, "The frames' reply.", "steer", &root)
	_, copies := releaseOneBroadcast(t, head, "The frames' broadcast.", s)
	ask := releaseOneWriterAsk(t, head, issue, "Should the store keep the drafts for a week?")
	releaseOneRewrite(t, head, ask)
	question := releaseOneSideQuestion(t, roll.database, ask)
	definition := releaseOneDefine(t, head, ask)
	mention := releaseOneMention(t, head, issue, "An issue comment that mentions S.", "session:"+s)
	for _, post := range []string{carried, carriedCopies[s]} {
		requireReleaseOneStatus(t, "release 1's retry of the carried post "+post, releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
			map[string]any{"delivery": "steer", "target": "session:" + s}, asReleaseOnePerson()), http.StatusCreated)
	}

	frameOf := func(post, session string, from int) releaseOneSend {
		t.Helper()
		sends := roll.listener.awaitSends(t, post, from+1, releaseOneRelayWait, "the frame of "+post)
		for _, send := range sends[from:] {
			if send.target == session && send.sender == releaseOneHeadSender {
				return send
			}
		}
		t.Fatalf("release 1 sent no frame of %s to %s: %+v", post, session, sends)
		return releaseOneSend{}
	}
	cases := []struct {
		kind, post, session string
		from                int
		carried             bool
		broadcast           string
	}{
		{"direct post", root, s, 0, false, ""},
		{"reply in a direct conversation", reply, s, 0, false, ""},
		{"broadcast copy", copies[s], s, 0, false, "any"},
		{"Ask Rewrite side question", question, releaseOneWriter, 0, false, ""},
		{"Define side question", definition, releaseOneWriter, 0, false, ""},
		{"carried direct post", carried, s, 1, true, ""},
		{"broadcast copy", carriedCopies[s], s, 1, true, broadcast},
	}
	for _, c := range cases {
		send := frameOf(c.post, c.session, c.from)
		var want, got any
		if err := json.Unmarshal(fixtures[c.kind], &want); err != nil || fixtures[c.kind] == nil {
			t.Fatalf("the frames fixture holds no %s: %v", c.kind, err)
		}
		if err := json.Unmarshal(send.frame, &got); err != nil {
			t.Fatalf("decode the frame of %s: %v", c.post, err)
		}
		for _, diff := range releaseOneMemberDiffs("frame", want, got) {
			t.Errorf("%s %s: %s", c.kind, c.post, diff)
		}
		frame, payload := decodeReleaseOneFrame(t, send)
		if frame.Event.Type != "comment.created" || frame.Event.IssueKey != nil || (frame.Event.Project != nil && *frame.Event.Project != "") {
			t.Errorf("%s %s: event type %q, issue_key %v, project %v; want comment.created with no issue and no project", c.kind, c.post, frame.Event.Type, frame.Event.IssueKey, frame.Event.Project)
		}
		if string(payload["direct_session_id"]) != strconv.Quote(c.session) {
			t.Errorf("%s %s: payload.direct_session_id is %s, want %q", c.kind, c.post, payload["direct_session_id"], c.session)
		}
		if keys := slices.Sorted(maps.Keys(frame.Delivery)); !slices.Equal(keys, []string{"attempt", "comment_id", "mode", "target"}) {
			t.Errorf("%s %s: the delivery line holds %v, want attempt, comment_id, mode and target alone", c.kind, c.post, keys)
		}
		if c.carried && (frame.Event.ID != 0 || frame.Event.Seq != 0) {
			t.Errorf("%s %s: the carried post's frame carries event.id %d and event.seq %d, want 0 and 0", c.kind, c.post, frame.Event.ID, frame.Event.Seq)
		}
		switch c.broadcast {
		case "":
		case "any":
			if string(payload["broadcast_id"]) == "null" {
				t.Errorf("%s %s: the copy's frame carries no broadcast_id", c.kind, c.post)
			}
		default:
			if string(payload["broadcast_id"]) != strconv.Quote(c.broadcast) {
				t.Errorf("%s %s: the carried copy's frame carries broadcast_id %s, want %q", c.kind, c.post, payload["broadcast_id"], c.broadcast)
			}
		}
	}
	_, payload := decodeReleaseOneFrame(t, frameOf(mention, s, 0))
	if string(payload["direct_session_id"]) != "null" {
		t.Errorf("the issue comment's frame carries direct_session_id %s, want null", payload["direct_session_id"])
	}
}

// ───── (21) release 1's answer to a carried attempt shows on the base ───────

// TestAHeadAnswerToACarriedAttemptShowsOnTheBase: release 1 answers a carried attempt; the answer
// is carried to the message side; after release 1 stops, the base shows the answer in the thread
// and stores no second answer to that attempt.
func TestAHeadAnswerToACarriedAttemptShowsOnTheBase(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	s := releaseOneSessionID()
	message := releaseOneDirectMessage(t, base, s, "A carried message S answers on release 1.", "steer", nil)
	requireReleaseOneDeliveredOnce(t, roll, message, s, releaseOneOnTime, "the carried message")
	stop(t, base)
	head := roll.startHead(t)
	answer := releaseOneSessionAnswer(s, "S answers the carried attempt on release 1.", 1)
	requireReleaseOneStatus(t, "S's answer on release 1", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+message+"/direct-replies", answer, agentBearer()), http.StatusCreated)
	stop(t, head)
	base = roll.startBase(t)
	thread := requireReleaseOneStatus(t, "the base's read of the thread", releaseOneCall(t, base, http.MethodGet, "/api/v1/messages/"+message, nil, asReleaseOnePerson()), http.StatusOK)
	if !strings.Contains(string(thread.body), "S answers the carried attempt on release 1.") {
		t.Errorf("the base's thread does not show release 1's answer: %s", thread)
	}
	repeat := releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+message+"/reply", answer, agentBearer())
	if repeat.status == http.StatusCreated {
		t.Errorf("the base stored a second answer to the answered attempt: %s", repeat)
	}
	if replies := releaseOneCount(t, roll.database, "count the answers",
		`select count(*) from comments where reply_to = $1::uuid and author->>'id' = $2`, message, s); replies != 1 {
		t.Errorf("the thread holds %d answers of S, want one", replies)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (24) the base takes the role holder's answer to a moved reply ────────

// TestABaseTakesTheRoleHoldersAnswerToAMovedReplyAfterARollback: release 1 writes a reply in a moved
// issue thread with one role mention R and sends the attempt to R's holder H0; R moves to H; after a
// rollback to the base alone, H answers on the base, whose check reads the carried message's target
// (lookUpRoleHolderReply), and the answer is stored once as the attempt's reply.
func TestABaseTakesTheRoleHoldersAnswerToAMovedReplyAfterARollback(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	base := roll.startBase(t)
	issue := roll.makeIssue(t, base, "RRH")
	root := releaseOneIssueMessage(t, base, issue, "The moved thread's root.", "", nil)
	stop(t, base)
	role, first, holder := "r-rh-"+strings.ToLower(uniqueProjectKey(t, "R")), releaseOneSessionID(), releaseOneSessionID()
	roll.listener.setRole(role, first)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	reply := releaseOneID(t, "release 1's reply mentioning the role", releaseOneCall(t, head, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Release 1's reply for the role.", "reply_to": root, "mentions": []map[string]string{{"target": "role:" + role}}},
		asReleaseOnePerson()), http.StatusCreated)
	requireReleaseOneDeliveredOnce(t, roll, reply, first, releaseOneRelayWait, "the reply's attempt to H0")
	roll.listener.setRole(role, holder)
	stop(t, head)
	base = roll.startBase(t)
	answer := map[string]any{"actor": releaseOneSessionActor(holder), "attempt": 1, "body": "H answers the moved reply on the base.", "target": "role:" + role}
	requireReleaseOneStatus(t, "H's answer on the base", releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+reply+"/reply", answer, agentBearer()), http.StatusCreated)
	if repeat := releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+reply+"/reply", answer, agentBearer()); repeat.status == http.StatusCreated {
		t.Errorf("the base stored H's answer twice: %s", repeat)
	}
	if attempts := releaseOneAttempts(t, roll.database, reply); len(attempts) == 0 || attempts[0].Reply == nil {
		t.Errorf("H's answer is not the attempt's reply: %+v", attempts)
	}
	// An answer's comment names the post it answers in answers and its thread's head, the root, in
	// reply_to (20261223091103_messages_mirror's rules).
	if replies := releaseOneCount(t, roll.database, "count H's answers",
		`select count(*) from comments where answers = $1::uuid and author->>'id' = $2`, reply, holder); replies != 1 {
		t.Errorf("the thread holds %d answers of H, want one", replies)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (27) a base plugin holder's answer to an ownerless role post is stored ─

// TestABasePluginHoldersAnswerToAnOwnerlessRolePostIsStored: release 1 keeps an attempt of an
// ownerless carried role post, R having no live holder; a base-release session takes R and answers
// at POST /api/v1/comments/{id}/reply. On a base process the answer gets the guard's 403
// THREAD_FORBIDDEN, a listed cost; release 1 stores it as the attempt's reply and sets that session
// as the post's owner.
func TestABasePluginHoldersAnswerToAnOwnerlessRolePostIsStored(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	// No base process is killed here: release 1 relays a base message intent only once no base
	// process is live, and a killed one stays live in the registry until its window lapses.
	carried := seedReleaseOneCarried(t, roll, "ROR")
	post := carried.shapes[storetest.ShapeRoleNoSession][0]
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	testwait.Until(t, "release 1 to keep the role post's attempt for R's next holder", func() ([]releaseOneSend, bool) {
		sends := roll.listener.sendsOf(post, releaseOneHeadSender)
		return sends, slices.ContainsFunc(sends, func(send releaseOneSend) bool { return send.kept })
	})
	holder := releaseOneSessionID()
	roll.listener.setRole(carried.role, holder)
	answer := releaseOneSessionAnswer(holder, "The new holder answers the kept role post.", 1)
	base := roll.startBase(t)
	refused := releaseOneCall(t, base, http.MethodPost, "/api/v1/comments/"+post+"/reply", answer, agentBearer())
	if refused.status != http.StatusForbidden || refused.code() != "THREAD_FORBIDDEN" {
		t.Errorf("the base answered the holder's answer %s, want 403 THREAD_FORBIDDEN", refused)
	}
	requireReleaseOneStatus(t, "release 1 stores the holder's answer", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+post+"/reply", answer, agentBearer()), http.StatusCreated)
	if owner, _ := releaseOneOwner(t, roll.database, post); owner != holder {
		t.Errorf("the ownerless role post's owner is %q after its holder's answer, want %s", owner, holder)
	}
	if attempts := releaseOneAttempts(t, roll.database, post); len(attempts) == 0 || attempts[0].Reply == nil {
		t.Errorf("the holder's answer is not the attempt's reply: %+v", attempts)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (13) a base-written role message takes its owner on reach ────────────

// releaseOneRoleMessage writes, by SQL as the base's writer leaves one, alice's message with no
// issue to role, its attempt 1 pending with no session, which the base writes as the empty string
// (api/messages.go at the base pin), and its delivery intent, and answers its id: the base serves
// no route that writes such a message, and a base relay sends it. With held, the intent is written
// in back-off, so no relay takes it until releaseOneEndBackOff: either build's relay writes the
// holder it resolves onto the attempt when it takes the intent, before it sends, and the mirror
// then makes that holder the post's owner.
func releaseOneRoleMessage(t *testing.T, database *store.Store, role, body string, held bool) string {
	t.Helper()
	var id string
	releaseOneScan(t, database, "write alice's message to the role", `
		with written as (
			insert into messages (author, body, target) values ('{"kind":"user","id":"alice","proven":true}', $2, 'role:' || $1) returning id
		), attempt as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			select id, 1, 'steer', '', 'pending', '{"kind":"user","id":"alice","proven":true}' from written
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id, next_attempt_at)
		select 'message', id, 'role:' || $1, 1, 'agent:' || $1, $1, 'direct', 'steer', id::text || ':steer',
		       case when $3::boolean then now() + interval '1 hour' end
		from written
		returning post_id::text`, []any{role, body, held}, &id)
	return id
}

// releaseOneEndBackOff ends the back-off of post's pending intents and wakes the intent pass of
// the process holding the outbox, which armed its timer at the back-off's end: an update notifies
// nothing, so this sends the notice an intent's insert sends (delivery_intents_notify).
func releaseOneEndBackOff(t *testing.T, database *store.Store, post string) {
	t.Helper()
	releaseOneExec(t, database, "end the back-off of "+post+"'s intent", `
		update delivery_intents set next_attempt_at = null where post_id = $1::uuid and state = 'pending'`, post)
	releaseOneExec(t, database, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
}

// requireReleaseOneParties fails the test unless the node of post holds parties.
func requireReleaseOneParties(t *testing.T, database *store.Store, post string, want []string, when string) {
	t.Helper()
	slices.Sort(want)
	got, ok := releaseOneParties(t, database, post)
	if !ok || !slices.Equal(got, want) {
		t.Errorf("%s: the node of %s holds parties %v (node written %v), want %v", when, post, got, ok, want)
	}
}

func TestABaseWrittenRoleMessageTakesItsOwnerOnReachFromTheBase(t *testing.T) {
	t.Parallel()
	testBaseWrittenRoleMessageTakesItsOwnerOnReach(t, false, false)
}

func TestABaseWrittenRoleMessageTakesItsOwnerOnReachAfterTheBaseStops(t *testing.T) {
	t.Parallel()
	testBaseWrittenRoleMessageTakesItsOwnerOnReach(t, true, false)
}

func TestABaseWrittenRoleMessageTakesItsOwnerOnReachFromAKeptAttempt(t *testing.T) {
	t.Parallel()
	testBaseWrittenRoleMessageTakesItsOwnerOnReach(t, false, true)
}

func testBaseWrittenRoleMessageTakesItsOwnerOnReach(t *testing.T, headPublishes, kept bool) {
	t.Helper()
	var readings releaseOneOwnerlessReadings
	t.Run("roll", func(t *testing.T) {
		roll := newReleaseOneRoll(t, true)
		defer roll.logActions(t)
		readings.readRoll(t, roll.database)
		dispatchSlots.reserve(t, 2)
		role, holder := "r-own-"+strings.ToLower(uniqueProjectKey(t, "R")), releaseOneSessionID()
		if !kept {
			roll.listener.setRole(role, holder)
		}
		broker := ciphertokentest.NewStubBroker(t)
		var base, head *dispatchProcess
		if headPublishes {
			head = roll.startHead(t, releaseOneBrokerEnv(t, broker))
			awaitReleaseOnePublisher(t, head, "release 1")
			base = roll.startBase(t)
		} else {
			base = roll.startBase(t)
			awaitReleaseOnePublisher(t, base, "the base")
			head = roll.startHead(t, releaseOneBrokerEnv(t, broker))
		}
		issue := roll.makeIssue(t, base, "ROW")
		hToken := releaseOneTokenReader(broker, ciphertokentest.NewCaller(t), holder, roll.project)
		alice := graphstore.PartyPerson(dispatchTestLogin)
		releaseCensus := holdWorkerLeases(t, "the census ticks", roll.database, []string{docs.BlockIndexLease}, base, head)
		post := releaseOneRoleMessage(t, roll.database, role, "A base message to the role.", true)
		if owner, carriedRole := releaseOneOwner(t, roll.database, post); owner != "" || carriedRole == "" {
			t.Fatalf("the carried comment of the role message has owner %q and mark %q, want no owner and the role's mark", owner, carriedRole)
		}
		requireReleaseOneReads(t, head, issue, post, releaseOneOpenViewer(), false, "with no owner")
		requireReleaseOneReads(t, head, issue, post, hToken, false, "with no owner")
		requireReleaseOneReads(t, head, issue, post, releaseOnePersonReader(), true, "with no owner")
		runReleaseOneCensusTick(t, roll.database)
		requireReleaseOneParties(t, roll.database, post, []string{alice, "role:" + role}, "with no owner")

		if headPublishes {
			stop(t, base)
		}
		releaseOneEndBackOff(t, roll.database, post)
		if kept {
			// The base appends no event of a message on no issue to a role ("ownerless event
			// requires session target", events/broker.go at the base pin), so its relay publishes
			// the attempt and neither keeps nor settles it, and holds no later send behind it.
			testwait.Until(t, "the base's relay to publish the role message's attempt", func() ([]releaseOneSend, bool) {
				sends := roll.listener.sendsOf(post, releaseOneBaseSender)
				return sends, len(sends) > 0
			})
			if attempts := releaseOneAttempts(t, roll.database, post); len(attempts) != 1 || attempts[0].State != model.DeliveryStatePending {
				t.Errorf("the base's relay left the role message's attempts as %+v, want its one attempt pending", attempts)
			}
			other := releaseOneSessionID()
			later := releaseOneDirectMessage(t, base, other, "A later base message to another session.", "steer", nil)
			requireReleaseOneDeliveredOnce(t, roll, later, other, releaseOneOnTime, "the base's later message to another session")
			stop(t, base)
			awaitReleaseOnePublisher(t, head, "release 1 once the last base process ended")
			testwait.Until(t, "release 1 to keep the role message's attempt for R's next holder", func() ([]releaseOneAttempt, bool) {
				attempts := releaseOneAttempts(t, roll.database, post)
				return attempts, len(attempts) == 1 && attempts[0].State == model.DeliveryStateQueued
			})
			if sends := roll.listener.sendsOf(post, releaseOneHeadSender); len(sends) != 1 || !sends[0].kept {
				t.Errorf("release 1 sent the role message's attempt as %+v, want one send kept for R's next holder", sends)
			}
			roll.listener.setRole(role, holder)
			requireReleaseOneStatus(t, "H's answer to the kept attempt", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+post+"/reply",
				releaseOneSessionAnswer(holder, "H answers the kept role message.", 1), agentBearer()), http.StatusCreated)
		} else {
			requireReleaseOneDeliveredOnce(t, roll, post, holder, releaseOneRelayWait, "the role message's attempt to H")
		}
		testwait.Until(t, "the role message's owner to become H", func() (string, bool) {
			owner, _ := releaseOneOwner(t, roll.database, post)
			return owner, owner == holder
		})
		releaseOneNamedH := headPublishes || kept
		if releaseOneNamedH {
			requireReleaseOneParties(t, roll.database, post, []string{alice, "session:" + holder}, "before the next census tick, release 1 having named H")
		} else {
			requireReleaseOneReads(t, head, issue, post, hToken, true, "the base's relay having named H")
			requireReleaseOneParties(t, roll.database, post, []string{alice, "role:" + role}, "before release 1's next census tick, the base having named H")
			runReleaseOneCensusTick(t, roll.database)
			requireReleaseOneParties(t, roll.database, post, []string{alice, "session:" + holder}, "after release 1's census tick")
		}
		releaseCensus()
		if !kept {
			// A post to a role names its attempt by the role's mention, so the answer names it.
			answer := releaseOneSessionAnswer(holder, "H answers the role message.", 1)
			answer["target"] = "role:" + role
			requireReleaseOneStatus(t, "H's answer on release 1", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
				answer, agentBearer()), http.StatusCreated)
		}
		if attempts := releaseOneAttempts(t, roll.database, post); len(attempts) == 0 || attempts[0].Reply == nil {
			t.Errorf("H's answer is not the attempt's reply: %+v", attempts)
		}
		requireReleaseOneReads(t, head, issue, post, hToken, true, "after H's answer")
	})
	readings.require(t, 1)
}

func TestTheOwnerCheckRefusesAnUnmarkedCommentWithNoOwner(t *testing.T) {
	t.Parallel()
	var readings releaseOneOwnerlessReadings
	t.Run("roll", func(t *testing.T) {
		roll := newReleaseOneRoll(t, true)
		defer roll.logActions(t)
		readings.readRoll(t, roll.database)
		_, err := roll.database.Pool.Exec(context.Background(),
			`insert into comments (author, body) values ('{"kind":"user","id":"alice"}', 'A comment with no owner and no mark.')`)
		if err == nil {
			t.Errorf("an unmarked comment with no owner was stored: the owner check took it")
		}
	})
	readings.require(t, 1)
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

// ───── (19) base writes between the triggers and the copy are equal after it ─

// TestBaseWritesBetweenTheTriggersAndTheCopyAreEqualAfterIt: release 1's migrations are applied
// through the mirror's arm (f-migrations (M6)), the base writes, edits, deletes and settles moved
// posts through its API, with a base comment-route reply to a carried post written there, whose
// attempts, mentions and refs the copy's delete leaves; then the copy migrations run and release
// 1's CopyMovedEmbeddings reaches done, and each moved post's and attempt's two sides are equal.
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
		t.Fatalf("run the copy migrations: %v", err)
	}
	awaitReleaseOneCopyDone(t, roll.database)
	for _, diff := range releaseOneMovedDiffs(t, roll.database) {
		t.Error(diff)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (22) a base-noded direct post resolves on release 1 ──────────────────

// TestABaseNodedDirectPostResolvesOnTheHeadBeforeAndAfterTheCensus: a direct post the base's graph
// census gave a node with no parties, and a post the base writes after release 1's migrations, each
// resolve by reference on release 1 under the session rule before release 1's census tick, and
// with their author, state and parties after it.
func TestABaseNodedDirectPostResolvesOnTheHeadBeforeAndAfterTheCensus(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 3)
	s, other := releaseOneSessionID(), releaseOneSessionID()
	// The base's census is a pass of its block index, which runs at a process's start and a full
	// interval (30 s) after its last pass, and which skips a period a pass of either build already
	// served under the one lease: the test holds the lease while release 1 and the first base
	// process start, so each skips its first pass, and a second base process's first pass gives
	// both posts nodes.
	releaseFirst := holdWorkerLeases(t, "the first processes' starts", roll.database, []string{docs.BlockIndexLease})
	head := roll.startHead(t)
	issue := roll.makeIssue(t, head, "RNC")
	post := releaseOneDirectPost(t, head, s, "A direct post the base's census notes first.", "steer", nil)
	stop(t, head)
	base := roll.startBase(t)
	written := releaseOneDirectMessage(t, base, s, "A post the base writes after the migrations.", "steer", nil)
	t.Logf("release 1's direct post is %s, the base's post %s", post, written)
	releaseFirst()
	roll.startBase(t)
	// The base's census names a comment from its comment.created event alone; the post the base
	// writes is a message to it, whose comment the mirror writes with no node, so only release 1's
	// census gives that one a node.
	testwait.Until(t, "the base's census to give "+post+" a node", func() ([]string, bool) {
		parties, ok := releaseOneParties(t, roll.database, post)
		return parties, ok
	})
	if parties, _ := releaseOneParties(t, roll.database, post); len(parties) != 0 {
		t.Logf("the base's node of %s holds parties %v", post, parties)
	}
	releaseCensus := holdWorkerLeases(t, "the census ticks", roll.database, []string{docs.BlockIndexLease}, base)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	head = roll.startHead(t, releaseOneBrokerEnv(t, broker))
	for _, id := range []string{post, written} {
		requireReleaseOneReads(t, head, issue, id, releaseOneTokenReader(broker, caller, s, roll.project), true, "before release 1's census tick")
		requireReleaseOneReads(t, head, issue, id, releaseOneTokenReader(broker, caller, other, roll.project), false, "before release 1's census tick")
		requireReleaseOneReads(t, head, issue, id, releaseOnePersonReader(), true, "before release 1's census tick")
	}
	runReleaseOneCensusTick(t, roll.database)
	releaseCensus()
	for _, id := range []string{post, written} {
		requireReleaseOneParties(t, roll.database, id, []string{graphstore.PartyPerson(dispatchTestLogin), "session:" + s}, "after release 1's census tick")
		var state, author string
		releaseOneScan(t, roll.database, "read the node of "+id,
			`select state, coalesce(made_by->>'id', '') from graph_nodes where kind = 'comment' and id = $1`, []any{id}, &state, &author)
		if state != "live" || author != dispatchTestLogin {
			t.Errorf("after release 1's census tick the node of %s is %s by %q, want live by %s", id, state, author, dispatchTestLogin)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── searches ─────────────────────────────────────────────────────────────

// releaseOneSearchHit is one hit of GET /api/v1/search.
type releaseOneSearchHit struct {
	Kind    string  `json:"kind"`
	ID      string  `json:"id"`
	BlockID *string `json:"block_id"`
}

// releaseOneSearch is every hit p answers reader's search for q.
func releaseOneSearch(t *testing.T, p *dispatchProcess, q string, reader releaseOneReader) []releaseOneSearchHit {
	t.Helper()
	return releaseOneSearchAt(t, p, q, reader, "")
}

// releaseOneSearchAt is releaseOneSearch at the cut at, the present where at is "".
func releaseOneSearchAt(t *testing.T, p *dispatchProcess, q string, reader releaseOneReader, at string) []releaseOneSearchHit {
	t.Helper()
	query := url.Values{"q": {q}, "limit": {"50"}}
	if at != "" {
		query.Set("as_of", at)
	}
	path := "/api/v1/search?" + query.Encode()
	if reader.session != "" {
		path = releaseOneAs(path, reader.session)
	}
	answer := requireReleaseOneStatus(t, reader.name+"'s search for "+q, releaseOneCall(t, p, http.MethodGet, path, nil, reader.header), http.StatusOK)
	var page struct {
		Results []releaseOneSearchHit `json:"results"`
	}
	if err := json.Unmarshal(answer.body, &page); err != nil {
		t.Fatalf("decode the search for %s: %v: %s", q, err, answer)
	}
	return page.Results
}

// releaseOneFound is the hit of id among hits, and whether there is one.
func releaseOneFound(hits []releaseOneSearchHit, id string) (releaseOneSearchHit, bool) {
	at := slices.IndexFunc(hits, func(hit releaseOneSearchHit) bool { return hit.ID == id })
	if at < 0 {
		return releaseOneSearchHit{}, false
	}
	return hits[at], true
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

// releaseOneEmbedderEnv is each build's DISPATCH_EMBEDDER settings for the one fixture embedder: the
// same deployment, so both share one active identity, under a key of each build's own, so each call
// names its build.
func releaseOneEmbedderEnv(fake *azureEmbeddingsFake, sender string) map[string]string {
	return fake.settingsKeyed("release-one-embed", "release-one-"+sender)
}

// ───── (5) the base's search and reads give no text of a direct post ────────

// TestTheBaseSearchAndReadsGiveNoTextOfADirectPost: search_items holds no row of a moved or a new
// direct post after the base's queue drain; with the direct posts stored, search_items_fill reset
// (done false, cursor at the start) and the base's fill run, search_items again holds none and the
// base finds none by words. The base's search, under a person outside the conversation, finds no
// moved and no new direct post by words or by meaning, with both builds' embedder the fixture that
// answers the word-hash vector, so a query sharing a word with the post would find it by meaning
// where a base read let it through. The base's by-id, reference and prefix reads, and its PUT
// /api/v2/comments/{id}/state with the present state, refuse a direct post with no text of it, and
// its event log gives at most the first 32,000 units of a direct post's body, one of 42,000 units
// and more in three blocks, each within the block cap (contracts.DispatchBlockUnits).
func TestTheBaseSearchAndReadsGiveNoTextOfADirectPost(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	fake := startAzureEmbeddingsFake(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t, releaseOneEmbedderEnv(fake, releaseOneBaseSender))
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t, releaseOneEmbedderEnv(fake, releaseOneHeadSender))
	issue := roll.makeIssue(t, base, "RSR")
	s := releaseOneSessionID()
	word := "zygomorphic" + strings.ToLower(uniqueProjectKey(t, "W"))
	moved := releaseOneDirectMessage(t, base, s, "A moved direct post the base must not find: "+word+".", "steer", nil)
	fresh := releaseOneDirectPost(t, head, s, "A new direct post the base must not find: "+word+".", "steer", nil)
	long := releaseOneDirectPost(t, head, s, strings.Join(slices.Repeat([]string{strings.Repeat("A long direct post. ", 700)}, 3), "\n\n"), "steer", nil)
	sentinel := releaseOneMention(t, base, issue, "The sentinel the base's queue indexes after the direct posts: "+word+".")
	countRows := func() int {
		return releaseOneCount(t, roll.database, "count the direct posts' search rows",
			`select count(*) from search_items where id = any($1)`, []string{moved, fresh, long})
	}
	testwait.Until(t, "the base's queue to index the sentinel written after the direct posts", func() (int, bool) {
		held := releaseOneCount(t, roll.database, "count the sentinel's search rows", `select count(*) from search_items where id = $1`, sentinel)
		return held, held > 0
	})
	if rows := countRows(); rows != 0 {
		t.Errorf("after the base's queue drain search_items holds %d rows of the direct posts, want none", rows)
	}
	stop(t, head)
	releaseOneExec(t, roll.database, "reset the keyword fill of search_items", `update search_items_fill set done = false, kind = '', id = '', completed_at = null`)
	// A process runs the fill at its start and, once it reads done, never again (api's
	// RunSearchItemsFill at the base pin): a base process started after the reset runs it.
	base = roll.startBase(t, releaseOneEmbedderEnv(fake, releaseOneBaseSender))
	testwait.Until(t, "the base's fill of search_items to finish again", func() (bool, bool) {
		var done bool
		releaseOneScan(t, roll.database, "read the fill", `select done from search_items_fill`, nil, &done)
		return done, done
	})
	if rows := countRows(); rows != 0 {
		t.Errorf("after the base's fill search_items holds %d rows of the direct posts, want none", rows)
	}
	outsider := releaseOneReader{name: "a person outside the conversation", header: asUser("bob")}
	for _, q := range []string{word, "moved direct post the base must not find " + word} {
		hits := releaseOneSearch(t, base, q, outsider)
		for _, id := range []string{moved, fresh, long} {
			if hit, found := releaseOneFound(hits, id); found {
				t.Errorf("the base's search for %q finds the direct post %s: %+v", q, id, hit)
			}
		}
	}
	for _, id := range []string{moved, fresh} {
		for read, path := range map[string]string{
			"by id":        "/api/v1/comments/" + id,
			"by prefix":    "/api/v2/comments/" + id[:13],
			"by reference": "/api/v1/references?to=dispatch://" + issue + "/comment/" + id,
		} {
			answer := releaseOneCall(t, base, http.MethodGet, path, nil, asUser("bob"))
			if answer.status < 400 || strings.Contains(string(answer.body), word) {
				t.Errorf("the base's read of the direct post %s %s answered %s, want a refusal with no text of it", id, read, answer)
			}
		}
		state := releaseOneCall(t, base, http.MethodPut, "/api/v2/comments/"+id+"/state", map[string]any{"state": "open"}, asUser("bob"))
		if state.status < 400 || strings.Contains(string(state.body), word) {
			t.Errorf("the base's PUT of the direct post %s's present state answered %s, want a refusal with no text of it", id, state)
		}
	}
	log := requireReleaseOneStatus(t, "the base's event log", releaseOneCall(t, base, http.MethodGet, "/api/v1/events/log?limit=1000", nil, asReleaseOnePerson()), http.StatusOK)
	var events []struct {
		Payload struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(log.body, &events); err != nil {
		t.Fatalf("decode the base's event log: %v", err)
	}
	for _, event := range events {
		if event.Payload.ID == long && len(utf16.Encode([]rune(event.Payload.Body))) > 32000 {
			t.Errorf("the base's event log gives %d units of the long direct post's body, want at most 32,000", len(utf16.Encode([]rune(event.Payload.Body))))
		}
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

// ───── (8) the keyword fill pauses at a direct post on the base ─────────────

// releaseOneEventOf is the id of the newest event whose payload names post.
func releaseOneEventOf(t *testing.T, database *store.Store, post string) int64 {
	t.Helper()
	return testwait.Until(t, "the event of "+post, func() (int64, bool) {
		var id int64
		releaseOneScan(t, database, "read the event of "+post, `select coalesce(max(id), 0) from events where payload->>'id' = $1`, []any{post}, &id)
		return id, id > 0
	})
}

// TestTheKeywordFillPausesAtADirectPostOnTheBase: while a base process holds the keyword fill, it
// stops at release 1's first direct post's event and writes no later version; once a release-1
// process holds it, every version from that cursor is written and the direct post has none.
func TestTheKeywordFillPausesAtADirectPostOnTheBase(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	base.awaitLog(t, keywordFillTookLine)
	head := roll.startHead(t)
	issue := roll.makeIssue(t, base, "RKF")
	s := releaseOneSessionID()
	post := releaseOneDirectPost(t, head, s, "A direct post the base's keyword fill pauses at.", "steer", nil)
	event := releaseOneEventOf(t, roll.database, post)
	later := releaseOneMention(t, base, issue, "A comment after the direct post.")
	laterEvent := releaseOneEventOf(t, roll.database, later)
	before := int64(releaseOneCount(t, roll.database, "read the newest event before the direct post's", `select coalesce(max(id), 0) from events where id < $1`, event))
	testwait.Until(t, "the base's keyword fill to read up to the event before the direct post's", func() (int64, bool) {
		cursor := textversionstest.Cursor(t, roll.database)
		return cursor, cursor >= before
	})
	testwait.Span(t, 3*releaseOneSweep, "a fill stopped at the direct post's event writes no version and moves no cursor, so no state changes to wait on, and its ticks run in the base process, which synctest does not reach; so only a span of its ticks once it reached the event before shows it stays there")
	if cursor := textversionstest.Cursor(t, roll.database); cursor >= event {
		t.Errorf("the base's keyword fill moved its cursor to %d, at or past the direct post's event %d", cursor, event)
	}
	if rows := releaseOneCount(t, roll.database, "count the later versions",
		`select count(*) from search_text_versions where event_id >= $1`, event); rows != 0 {
		t.Errorf("the base's keyword fill wrote %d versions at or after the direct post's event %d", rows, event)
	}
	stop(t, base)
	head.awaitLog(t, keywordFillTookLine)
	testwait.Until(t, "release 1's keyword fill to write every version from the base's cursor", func() (int64, bool) {
		cursor := textversionstest.Cursor(t, roll.database)
		return cursor, cursor >= laterEvent
	})
	if rows := releaseOneCount(t, roll.database, "count the later comment's versions",
		`select count(*) from search_text_versions where kind = 'comment' and id = $1`, later); rows == 0 {
		t.Errorf("release 1's keyword fill wrote no version of the comment after the direct post")
	}
	if rows := releaseOneCount(t, roll.database, "count the direct post's versions",
		`select count(*) from search_text_versions where id = $1`, post); rows != 0 {
		t.Errorf("the direct post has %d keyword versions, want none", rows)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (28) the vector pass holds each owner key until it commits ───────────

// releaseOnePendingWindow writes, by SQL as the base's window arm leaves one, a pending
// message_block window of post holding text, which no scan has claimed: the migration parks it and
// gives it an eligible comment_block twin.
func releaseOnePendingWindow(t *testing.T, database *store.Store, post, text string) string {
	t.Helper()
	id := "message/" + post + "#pending"
	releaseOneExec(t, database, "write the pending window of "+post, `
		insert into embeddings (kind, id, text_snapshot, content_hash, covers, next_attempt_at)
		values ('message_block', $1, $2, encode(sha256(convert_to($2, 'UTF8')), 'hex'), array[$1], now())`, id, text)
	return id
}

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

	batch, err := roll.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = batch.Rollback(context.Background()) }()
	if _, err := docs.CopyMovedEmbeddingsBatch(ctx, batch); err != nil {
		t.Fatalf("the vector pass's batch: %v", err)
	}
	base = roll.startIndexedBase(t)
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
	storetest.WaitForLockWaiters(t, batch, 3)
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

// ───── (29) the vector pass keeps the windows release 1 wrote ───────────────

// TestTheVectorPassKeepsTheWindowsTheHeadWrote: the base writes post X before release 1's
// migrations, and its windows W1 are embedded; after the migrations release 1 edits X to text with
// fewer windows than W1, and, the test holding the leases until release 1's tick, its tick windows
// X (W2) before the vector pass reaches X; the pass then runs to done; both sides hold W2 alone,
// and each build's meaning search finds X by W2's text and not by W1's.
func TestTheVectorPassKeepsTheWindowsTheHeadWrote(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneIndexRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 3)
	var x string
	base, windower := roll.writeThenStartIndexedBase(t, func(base *dispatchProcess) {
		x = releaseOneIssueMessage(t, base, roll.makeIssue(t, base, "RVW"), releaseOneParagraphs("oldwindow", 6), "", nil)
	})
	releaseOneEmbeddedBefore(t, roll.database, "message", x)
	w1 := releaseOneWindowTexts(releaseOneWindows(t, roll.database, "message", x))
	stop(t, base, windower)
	if err := roll.database.Migrate(testwait.Context(t)); err != nil {
		t.Fatalf("run release 1's migrations: %v", err)
	}
	// Release 1 windows X at its block index's first pass after its edit: its first process skips
	// that pass while the test holds the leases, and a second makes it at its start, once the
	// period the base's pass served is forgotten, which no step of this row needs.
	forgetReleaseOnePasses(t, roll.database)
	releaseIndex := roll.holdIndex(t, "the head's tick")
	head := roll.startIndexedHead(t)
	requireReleaseOneStatus(t, "release 1's edit of X", releaseOneCall(t, head, http.MethodPatch, "/api/v1/comments/"+x,
		map[string]any{"body": releaseOneParagraphs("newwindow", 2)}, asReleaseOnePerson()), http.StatusOK)
	releaseIndex()
	roll.startIndexedHead(t)
	awaitReleaseOneCopyDone(t, roll.database)
	awaitReleaseOneDrained(t, roll.database, "release 1 to window and embed X", x)
	commentTexts := releaseOneWindowTexts(releaseOneWindows(t, roll.database, "comment", x))
	messageTexts := releaseOneWindowTexts(releaseOneWindows(t, roll.database, "message", x))
	if !slices.Equal(commentTexts, messageTexts) {
		t.Errorf("the two sides of X hold different windows: comment %q, message %q", commentTexts, messageTexts)
	}
	for _, text := range w1 {
		if slices.Contains(commentTexts, text) {
			t.Errorf("X keeps a window of its old text W1 after release 1's edit: %q", text)
		}
	}
	base = roll.startIndexedBase(t)
	// The fixture embeds hashed words, so a query reaches search's meaning floor (0.25) only sharing
	// enough words with the window; W2's second block alone holds every word of this one.
	w2Query := "newwindow1 newwindow1x newwindow paragraph 1 holds words"
	for name, p := range map[string]*dispatchProcess{"the base": base, "release 1": head} {
		if hit, found := releaseOneFound(releaseOneSearch(t, p, w2Query, releaseOnePersonReader()), x); !found || hit.BlockID == nil {
			t.Errorf("%s's search finds X by W2's text as %+v (found %v), want a meaning hit carrying a block_id", name, hit, found)
			t.Logf("%s's whole answer: %s", name, releaseOneCall(t, p, http.MethodGet,
				"/api/v1/search?"+url.Values{"q": {w2Query}, "limit": {"50"}}.Encode(), nil, asReleaseOnePerson()))
			t.Logf("X's windows: %v", releaseOneStrings(t, roll.database, "read X's windows", `
				select kind || ' ' || id || ' ' || coalesce(covers::text, '') || ' vector=' || (embedding is not null)::text || ' model=' || coalesce(model, '')
				from embeddings where id like 'message/' || $1 || '#%' or id like 'comment/' || $1 || '#%' order by kind, id`, x))
		}
		if _, found := releaseOneFound(releaseOneSearch(t, p, "oldwindow4 oldwindow4x", releaseOnePersonReader()), x); found {
			t.Errorf("%s's search finds X by W1's text", name)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (30) the migration carries the index debt of each moved post ─────────

// TestTheMigrationCarriesTheIndexDebtOfEachMovedPost: seeded through the base before release 1's
// migrations with moved posts X, which owes blocks, windows, a grammar pass and a forms pass, Y,
// which owes windows alone, Q, which holds a committed row in every paired table, Z, whose message
// window is pending at the migration, and Z2, whose pending window a base scan claims before the
// migration and whose call the fixture holds past the claim's first life while a release-1 scan
// runs. Right after the migrations both sides hold the same owed records of X, Y and Q and no owed
// record of any other moved post; after a drain settles Q's records on one side, both sides are
// equal again; Z's twin is claimable, Z is embedded once and its vector carries back to its parked
// row; Z2 is embedded once; and with the base stopped, two release-1 ticks index and embed X and Y
// alone. The migrate step records the block texts of revision 1 of a moved post P that the base
// embedded, and a search for the second of P's three paragraphs names that block on P's meaning
// hit, at the present and at a cut. A base edit of P after that drain, revision 2, changes P's
// second block in place and adds a fourth; while the index lease is held, each of the five readers
// (CurrentItemBlockText, ItemBlockAt, the target texts, and the covered-block pick at the present
// and at a cut) gives revision 2's exact text of each from the body, and once the lease is free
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
	pendingZ := releaseOnePendingWindow(t, roll.database, z, "Z's pending window holds indiarelease words.")
	stop(t, base)
	beforeTheCopy := releaseOneEmbeddedWindows(t, roll.database)
	if err := roll.database.Migrate(testwait.Context(t)); err != nil {
		t.Fatalf("run release 1's migrations: %v", err)
	}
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

	head := roll.startIndexedHead(t)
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
	testwait.Until(t, "the base's claim on Z2's window to lapse, so release 1's scan may take its twin", func() (int, bool) {
		claimed := releaseOneCount(t, roll.database, "count Z2's twins still claimed", `
			select count(*) from embeddings
			where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 and embedding is null and next_attempt_at > now()`, z2)
		return claimed, claimed == 0
	})
	releaseZ2()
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
		t.Errorf("Z's vector did not carry back to its parked row")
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

// ───── (32) a base settle settles the comment ───────────────────────────────

// TestABaseSettleSettlesTheComment: with release 1's migrations applied and no release-1 process
// yet, the base alone holds both leases; post A holds a block reference and a decisions-page link,
// and the base's edit of A removes one, so the side tables' owed-record triggers fire; the base
// writes a reply that names a block of moved post B; the base drains A and B whole. Then the base
// ends and release 1 takes both leases: both sides of A and B are equal, A and B are in no owed
// record on either side, and release 1 writes no body_sha256 and no embedding for them.
func TestABaseSettleSettlesTheComment(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneIndexRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	var issue, a, b string
	base, indexer := roll.writeThenStartIndexedBase(t, func(base *dispatchProcess) {
		issue = roll.makeIssue(t, base, "RBS")
		b = releaseOneIssueMessage(t, base, issue, "Post B holds a block another post cites: mikerelease.", "", nil)
		a = releaseOneIssueMessage(t, base, issue, "Post A cites "+issue+" and the decisions page dispatch://"+issue+"/decisions.", "", nil)
		requireReleaseOneStatus(t, "the base's edit of A", releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+a,
			map[string]any{"body": "Post A cites " + issue + " alone now."}, asReleaseOnePerson()), http.StatusOK)
	})
	awaitReleaseOneDrained(t, roll.database, "the base to index B", b)
	var block string
	releaseOneScan(t, roll.database, "read a block of B", `select block_id from comment_blocks where comment_id = $1::uuid order by block_id limit 1`, []any{b}, &block)
	releaseOneIssueMessage(t, base, issue, "A reply naming dispatch://"+issue+"/message/"+b+"#b-"+block+".", "", &b)
	// The reply is drained at a base process's first pass, as are the first writes: the processes
	// that served end, and the next base process starts on no served period, which no step needs.
	stop(t, base, indexer)
	forgetReleaseOnePasses(t, roll.database)
	base = roll.startIndexedBase(t)
	awaitReleaseOneDrained(t, roll.database, "the base to drain A and B whole", a, b)
	writes := map[string]int{a: releaseOneIndexWrites(t, roll.database, a), b: releaseOneIndexWrites(t, roll.database, b)}
	headCalls := len(roll.fake.callsOf("release-one-" + releaseOneHeadSender))
	stop(t, base)
	// Release 1's first pass, after the base's served period is forgotten, is the tick the row
	// reads; no step needs a served period.
	forgetReleaseOnePasses(t, roll.database)
	head := roll.startIndexedHead(t)
	awaitReleaseOnePassRecorded(t, roll.database, docs.BlockIndexLease, "release 1's index tick once it took the leases")
	testwait.Span(t, 3*releaseOneSweep, "an embed scan that finds nothing owed claims no row and calls no embedder, so it leaves no state to wait on, and it runs in release 1's process on its own timer, which synctest does not reach; so only a span of its scans shows it made no call for A and B")
	stop(t, head)
	for _, diff := range releaseOneMovedDiffs(t, roll.database) {
		t.Error(diff)
	}
	if owed := releaseOneCount(t, roll.database, "count A's and B's owed records", `
		select (select count(*) from comment_block_state where comment_id = any($1::uuid[]) and (owed_at is not null or windows_owed_at is not null))
		     + (select count(*) from message_block_state where message_id = any($1::uuid[]) and (owed_at is not null or windows_owed_at is not null))`,
		[]string{a, b}); owed != 0 {
		t.Errorf("A and B are in %d owed records after the base drained them", owed)
	}
	for post, before := range writes {
		if after := releaseOneIndexWrites(t, roll.database, post); after != before {
			t.Errorf("release 1 indexed %s again: %d writes, %d before it took the leases", post, after, before)
		}
	}
	if calls := len(roll.fake.callsOf("release-one-" + releaseOneHeadSender)); calls != headCalls {
		t.Errorf("release 1 made %d embed calls once it took the leases, want none for A and B", calls-headCalls)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (33) the base alone embeds a parked window through its twin ──────────

// TestTheBaseAloneEmbedsAParkedWindowThroughItsTwin: a moved post embedded before the migration
// that the vector pass has not reached; after release 1's migrations and with every release-1
// process stopped, a rollback, the base serves alone; it edits that post and another moved post
// and windows them, the first's rewritten windows getting their twins from the mirror's update and
// every comment_block row the base's writes give marked embeddings.moved, so its message-side
// window rows wait parked; its embed scan claims and embeds each eligible comment_block twin, and
// each message row's vector and embedded hash then equal its twin's.
func TestTheBaseAloneEmbedsAParkedWindowThroughItsTwin(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneIndexRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	var first, second string
	base, indexer := roll.writeThenStartIndexedBase(t, func(base *dispatchProcess) {
		issue := roll.makeIssue(t, base, "RPW")
		first = releaseOneIssueMessage(t, base, issue, releaseOneParagraphs("novemberbefore", 2), "", nil)
		second = releaseOneIssueMessage(t, base, issue, releaseOneParagraphs("oscarbefore", 2), "", nil)
	})
	releaseOneEmbeddedBefore(t, roll.database, "message", first)
	releaseOneEmbeddedBefore(t, roll.database, "message", second)
	stop(t, base, indexer)
	if err := roll.database.Migrate(testwait.Context(t)); err != nil {
		t.Fatalf("run release 1's migrations: %v", err)
	}
	// The base's edits are windowed at a new base process's first pass, once the period the first
	// processes served is forgotten, which no step of this row needs.
	forgetReleaseOnePasses(t, roll.database)
	roll.writeThenStartIndexedBase(t, func(base *dispatchProcess) {
		for post, stem := range map[string]string{first: "novemberafter", second: "oscarafter"} {
			requireReleaseOneStatus(t, "the base's edit of "+post, releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+post,
				map[string]any{"body": releaseOneParagraphs(stem, 2)}, asReleaseOnePerson()), http.StatusOK)
		}
	})
	for _, post := range []string{first, second} {
		awaitReleaseOneDrained(t, roll.database, "the base to embed "+post+"'s twins", post)
		for _, window := range releaseOneWindows(t, roll.database, "comment", post) {
			if !window.Moved {
				t.Errorf("the base's comment_block row %s is not marked moved", window.ID)
			}
		}
		if differ := releaseOneCount(t, roll.database, "compare "+post+"'s parked rows with their twins", `
			select count(*) from embeddings m left join embeddings c on c.kind = 'comment_block' and c.id = 'comment/' || substr(m.id, 9)
			where m.kind = 'message_block' and m.id like 'message/' || $1 || '#%'
			  and (c.id is null or m.embedding is distinct from c.embedding or m.embedded_hash is distinct from c.embedded_hash)`, post); differ != 0 {
			t.Errorf("%d message-side windows of %s differ from their twins in vector or embedded hash", differ, post)
		}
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

// ───── a release-1 attempt of a post deleted on the base is settled failed ─

// TestAReleaseOneAttemptOfAPostDeletedOnTheBaseIsSettledFailedUnsent: while a base process holds
// the outbox, release 1 opens a pending attempt to S of three posts: an issue comment of its own
// that mentions S, a moved post (a base issue message that release 1 Retries once the base has
// delivered it), and a direct post. A base process deletes the issue comment at the comment route
// (deleteCommentAs), which settles release 1's attempt as one of its own, and the moved post at the
// message route (deleteMessageAs), which under the guard leaves release 1's attempt to release 1;
// its delete of the direct post is refused 403 THREAD_FORBIDDEN and leaves the post and its pending
// attempt as they were. Once release 1 holds the outbox, the attempt of each deleted post reads
// failed, as main's delete settles one (contracts.DeletedPostDeliveryError), S receives no frame of
// either deleted post after its delete, and release 1 sends the direct post once.
func TestAReleaseOneAttemptOfAPostDeletedOnTheBaseIsSettledFailedUnsent(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	issue := roll.makeIssue(t, base, "RDB")
	s := releaseOneSessionID()
	target := "session:" + s

	moved := releaseOneIssueMessage(t, base, issue, "A base message release 1 retries and the base deletes.", target, nil)
	requireReleaseOneDeliveredOnce(t, roll, moved, s, releaseOneOnTime, "the base message's own attempt")
	retry := requireReleaseOneStatus(t, "release 1's Retry of the moved post", releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+moved+"/deliveries",
		map[string]any{"delivery": "steer", "target": target}, asReleaseOnePerson()), http.StatusCreated)
	// The base relays the mention attempt of a release-1 issue comment as one of its own, so the
	// listener turns the base's sends away until the deletes, which then find the attempt pending.
	stopFailing := roll.listener.failSends(func(sender, _ string) bool { return sender == releaseOneBaseSender })
	direct := releaseOneDirectPost(t, head, s, "A release-1 direct post whose delete the base refuses.", "steer", nil)
	mentioned := releaseOneMention(t, head, issue, "A release-1 comment that mentions S, which the base deletes before it is sent.", target)
	deleted := map[string]int{mentioned: 1, moved: releaseOneAnsweredAttempt(t, retry)}
	for post, attempt := range map[string]int{mentioned: deleted[mentioned], moved: deleted[moved], direct: 1} {
		if one := releaseOneAttemptOf(t, roll.database, post, target, attempt); one.State != model.DeliveryStatePending {
			t.Fatalf("release 1's attempt %d of %s reads %s while the base holds the outbox, want pending", attempt, post, one.State)
		}
	}

	directRows := releaseOnePostRows(t, roll.database, direct)
	refused := releaseOneCall(t, base, http.MethodDelete, "/api/v1/comments/"+direct, nil, asReleaseOnePerson())
	if refused.status != http.StatusForbidden || refused.code() != "THREAD_FORBIDDEN" {
		t.Errorf("the base's delete of release 1's direct post answered %s, want 403 THREAD_FORBIDDEN", refused)
	}
	if rows := releaseOnePostRows(t, roll.database, direct); rows != directRows {
		t.Errorf("the base's refused delete changed release 1's direct post:\nbefore:\n%s\nafter:\n%s", directRows, rows)
	}
	sent := map[string]int{}
	for post, path := range map[string]string{mentioned: "/api/v1/comments/" + mentioned, moved: "/api/v1/messages/" + moved} {
		requireReleaseOneStatus(t, "the base's delete of "+post, releaseOneCall(t, base, http.MethodDelete, path, nil, asReleaseOnePerson()), http.StatusOK)
		sent[post] = len(roll.listener.sendsOf(post, ""))
	}
	stopFailing()
	stop(t, base)
	awaitReleaseOnePublisher(t, head, "release 1")
	for post, attempt := range deleted {
		settled := testwait.Until(t, "release 1's attempt of "+post+", which the base deleted, to be settled", func() (releaseOneAttempt, bool) {
			one := releaseOneAttemptOf(t, roll.database, post, target, attempt)
			return one, one.State != model.DeliveryStatePending
		})
		if settled.State != model.DeliveryStateFailed || settled.Error == nil || *settled.Error != contracts.DeletedPostDeliveryError {
			t.Errorf("release 1's attempt of %s, which the base deleted, settled as %+v, want it failed with %q", post, settled, contracts.DeletedPostDeliveryError)
		}
	}
	requireReleaseOneDeliveredOnce(t, roll, direct, s, releaseOneRelayWait, "release 1's direct post, whose delete the base refused")
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after release 1 settled the deleted posts' attempts")
	for post, count := range sent {
		if sends := releaseOneSendsSince(roll, post, count); len(sends) > 0 {
			t.Errorf("S received %d frames of %s after the base deleted it: %+v", len(sends), post, sends)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}
