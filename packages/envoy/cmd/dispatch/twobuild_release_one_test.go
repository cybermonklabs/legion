//go:build twobuild_release_one

// The base's senders, readers and publisher must run on the shared database: frozen predicates
// cannot prove how the earlier binary handles release 1's rows. Each top-level test runs alone
// through its dispatch_twobuild_release_one_<snake_case_name>_test Bazel target.

package main

import (
	"cmp"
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

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// ───── (1) the base fails and doubles no release-1 post ────────────────────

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

// ───── a reply in a moved thread goes to its recipient on both builds ───────

// TestAReplyInAMovedThreadGoesToItsRecipientOnBothBuilds: an edit by either build gives a moved
// message to one session, and one to nobody, a mention of another session. Each build's message
// read still gives the target the message was written with, and a person's reply that names nobody,
// written through either build's message route, mentions that session alone, or nobody.
//
// Production change that fails it: a reader of release 1 that counts the mentions the thread's
// first post holds now.
func TestAReplyInAMovedThreadGoesToItsRecipientOnBothBuilds(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	head := roll.startHead(t)
	issue := roll.makeIssue(t, base, "RTR")
	written, added := "session:"+releaseOneSessionID(), releaseOneSessionID()
	builds := []struct {
		name    string
		process *dispatchProcess
	}{{"the base", base}, {"release 1", head}}
	for _, editor := range builds {
		for _, target := range []string{written, ""} {
			what := "a message to " + cmp.Or(target, "nobody") + " edited on " + editor.name
			root := releaseOneIssueMessage(t, base, issue, "Can this ship?", target, nil)
			if !releaseOneMovedPost(t, roll.database, root) {
				t.Fatalf("%s has no comment twin: the mirror carried nothing", what)
			}
			requireReleaseOneStatus(t, "the edit of "+what, releaseOneCall(t, editor.process, http.MethodPatch, "/api/v1/comments/"+root,
				map[string]any{"body": "Can this ship? [another](dispatch://agent/" + added + ")"}, asReleaseOnePerson()), http.StatusOK)
			for _, writer := range builds {
				read := requireReleaseOneStatus(t, "the read of "+what, releaseOneCall(t, writer.process, http.MethodGet, "/api/v2/messages/"+root, nil, asReleaseOnePerson()), http.StatusOK)
				if got := releaseOneTarget(t, read); got != target {
					t.Errorf("%s reads %s with the target %q, want %q", writer.name, what, got, target)
				}
				reply := releaseOneIssueMessage(t, writer.process, issue, "It is green now.", "", &root)
				var mentions []string
				releaseOneScan(t, roll.database, "read whom the reply mentions",
					`select coalesce(array_agg(target order by target), '{}') from comment_mentions where comment_id = $1`, []any{reply}, &mentions)
				if want := strings.Fields(target); !slices.Equal(mentions, want) {
					t.Errorf("a reply through %s to %s mentions %v, want %v", writer.name, what, mentions, want)
				}
			}
			roll.markPhase(t, what)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// releaseOneTarget is the target of the message answer holds, "" for none.
func releaseOneTarget(t *testing.T, answer httpAnswer) string {
	t.Helper()
	var read struct {
		Target *string `json:"target"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode the message: %v: %s", err, answer)
	}
	if read.Target == nil {
		return ""
	}
	return *read.Target
}

// ───── (26) an intent past its bound is failed and never sent ───────────────

// TestAnIntentPastItsBoundIsFailedAndNeverSent: a base message intent untried past its bound,
// written as the base's writer leaves one, is recorded failed with no publish by the base; and a
// release-1 intent the base leaves alone, untried past its bound, the base never fails and never
// sends, and release 1 settles it failed with no send, counted on the session subjects. Both builds
// bound an untried intent by the duplicate window from its commit (contracts.DeliveryDuplicateWindow;
// model.Bound in release 1, model.RetryDeadline in the guard's base), not by model.IntentMaxRetryAge,
// which bounds an intent first tried inside it, so both intents are written past that window.
func TestAnIntentPastItsBoundIsFailedAndNeverSent(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	s := releaseOneSessionID()
	untried := contracts.DeliveryDuplicateWindow.Seconds()
	post := releaseOneDirectPost(t, head, s, "A release-1 post past its intent's bound.", "steer", nil)
	releaseOneExec(t, roll.database, "put release 1's untried intent past its bound", `
		update delivery_intents set created_at = now() - make_interval(secs => $2) - interval '1 hour', claimed_at = null,
		       first_tried_at = null, attempt_count = 0, next_attempt_at = now()
		where post_id = $1::uuid and state = 'pending'`, post, untried)
	ageReleaseOneAttempts(t, roll.database, post)

	var message string
	releaseOneScanAttempts(t, roll.database, "write a base message whose intent is past its bound", `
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
		from written returning post_id::text`, []any{s, untried}, &message)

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

// releaseOneFixtureEvents names each event id the answers' write_recipients carry by its order
// among them, from 1: an id counts every event the roll's database holds, its template's included,
// so it moves with the template, and the order does not.
func releaseOneFixtureEvents(rows []releaseOneHeadAnswer) {
	named := map[float64]float64{}
	for _, row := range rows {
		body, _ := row.Body.(map[string]any)
		recipients, _ := body["write_recipients"].(map[string]any)
		ids, _ := recipients["event_ids"].([]any)
		for index, id := range ids {
			value, ok := id.(float64)
			if !ok {
				continue
			}
			if _, seen := named[value]; !seen {
				named[value] = float64(len(named) + 1)
			}
			ids[index] = named[value]
		}
	}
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
	releaseOneFixtureEvents(rows)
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
			testwait.Until(t, "release 1's own sends to end, whose outcome is no write of the base's", func() (int, bool) {
				pending := releaseOneCount(t, roll.database, "count release 1's pending attempts", `
					select count(*) from comment_deliveries d join comments c on c.id = d.comment_id
					where not c.moved and d.state = 'pending'`)
				return pending, pending == 0
			})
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
	// reply_to (20261227170023_messages_mirror's rules).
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
			`insert into comments (author, body, send_key_form) values ('{"kind":"user","id":"alice"}', 'A comment with no owner and no mark.', 'message')`)
		if err == nil {
			t.Errorf("an unmarked comment with no owner was stored: the owner check took it")
		}
	})
	readings.require(t, 1)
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

// ───── (32) a base settle settles the comment ───────────────────────────────

// TestABaseSettleSettlesTheComment: with release 1's migrations applied and no release-1 process
// yet, the base alone holds both leases; post A holds a block reference and a decisions-page link,
// and the base's edit of A removes one, so the side tables' owed-record triggers fire; the base
// writes a reply that names a block of moved post B; the base drains A, B and the reply whole and
// embeds their windows. Then the base ends and release 1 takes both leases: both sides of A and B
// are equal, A and B are in no owed record on either side, release 1 writes no body_sha256 for them
// and makes no embed call.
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
	reply := releaseOneIssueMessage(t, base, issue, "A reply naming dispatch://"+issue+"/message/"+b+"#b-"+block+".", "", &b)
	// The reply is drained at a base process's first pass, as are the first writes: the processes
	// that served end, and the next base process starts on no served period, which no step needs.
	stop(t, base, indexer)
	forgetReleaseOnePasses(t, roll.database)
	base = roll.startIndexedBase(t)
	// The drain writes the reply's windows and the base's embed scan embeds them after it, so the base
	// ends only once each of the three posts owes nothing on the comment side (releaseOneDrained).
	awaitReleaseOneDrained(t, roll.database, "the base to drain and embed A, B and the reply whole", a, b, reply)
	writes := map[string]int{a: releaseOneIndexWrites(t, roll.database, a), b: releaseOneIndexWrites(t, roll.database, b)}
	headCalls := len(roll.fake.callsOf("release-one-" + releaseOneHeadSender))
	stop(t, base)
	// Release 1's first pass, after the base's served period is forgotten, is the tick the row
	// reads; no step needs a served period.
	forgetReleaseOnePasses(t, roll.database)
	head := roll.startIndexedHead(t)
	awaitReleaseOnePassRecorded(t, roll.database, docs.BlockIndexLease, "release 1's index tick once it took the leases")
	awaitReleaseOnePassRecorded(t, roll.database, docs.MovedPostsLease, "release 1's moved posts' tick once it took the leases")
	testwait.Span(t, 3*releaseOneSweep, "an embed scan that finds nothing owed claims no row and calls no embedder, so it leaves no state to wait on, and it runs in release 1's process on its own timer, which synctest does not reach; so only a span of its scans shows it made no call")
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
	if calls := roll.fake.callsOf("release-one-" + releaseOneHeadSender); len(calls) != headCalls {
		var texts [][]string
		for _, call := range calls[headCalls:] {
			texts = append(texts, call.texts)
		}
		t.Errorf("release 1 made %d embed calls once it took the leases, want none: %q", len(calls)-headCalls, texts)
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
	storetest.CopyMovedPosts(t, roll.database)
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
