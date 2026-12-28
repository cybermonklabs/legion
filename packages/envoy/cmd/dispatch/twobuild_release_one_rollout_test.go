//go:build twobuild_release_one

// The rows of c-rollout that the bridge (migration 20261227170104) decides: what an act of the base
// carries to a comment release 1 changed (2), what a release-1 delete leaves the base (3), one number
// for each attempt (4), what a rollback does with release 1's Retries and what a Retry of the base
// does with one that waits (5), and the ordinary copy of a comment whose mention failed (7).
//
// TestBothBuildsNumberTheAttemptsOfAMessageAlike, TestARollbackSendsNoRetryOfReleaseOneAgain and
// TestABaseRetryTakesAWaitingRetryOfReleaseOneOver need a base that sends no attempt of release 1.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneRollAndRollback runs act on the posts that prepare writes, twice: while release 1 holds
// the publisher and a base process serves beside it, and once release 1 has stopped, as a rollback
// leaves the base. The second time prepare writes before release 1 stops, and act's head is nil.
func releaseOneRollAndRollback[P any](
	t *testing.T, roll *releaseOneRoll,
	prepare func(base, head *dispatchProcess, when string) P,
	act func(base, head *dispatchProcess, when string, posts P),
) {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t)
	const beside, after = "beside release 1", "after the rollback"
	act(base, head, beside, prepare(base, head, beside))
	roll.markPhase(t, beside)
	posts := prepare(base, head, after)
	stop(t, head)
	awaitReleaseOnePublisher(t, base, "the base after the rollback")
	act(base, nil, after, posts)
	roll.markPhase(t, after)
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (2) an act of the base on a post release 1 changed carries the act alone ─

// releaseOneChangedPosts is two messages of the base that release 1 changed: edited, on an issue,
// whose text release 1 replaced with one that holds stem, with a reply that quotes stem; and
// answered, a direct message to s whose attempt holds s's answer on release 1, in a conversation
// that release 1 dismissed.
type releaseOneChangedPosts struct {
	stem, s          string
	edited, quoting  string
	answered, answer string
}

// TestABaseActOnAPostReleaseOneChangedCarriesTheActAlone: release 1 edits a message, answers another
// and dismisses its conversation. The base then indexes the edited message again, stores an answer
// to it, opens an attempt at it and dismisses its thread, and the comment keeps release 1's text and
// its blocks, while each build reads the thread dismissed. The base's edit replaces that text, and
// the comment's history keeps it. Once the base deletes the message, no read of either build gives
// release 1's text, also not in the reply that quotes it. A second answer that the base takes becomes
// a reply beside the first, which the attempt keeps, and it brings the dismissed conversation back.
//
// Production changes that fail it: a bridge that carries the message's text or blocks at each write,
// and the comment holds the base's first text; a history row that holds the message's text, and the
// history lacks release 1's; a delete that leaves the comment, and the reads give its text.
//
// If this test fails because it is brittle, delete it.
func TestABaseActOnAPostReleaseOneChangedCarriesTheActAlone(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	releaseOneRollAndRollback(t, roll, func(base, head *dispatchProcess, when string) releaseOneChangedPosts {
		issue := roll.makeIssue(t, base, "RCA")
		posts := releaseOneChangedPosts{stem: "larkspur" + strings.ToLower(uniqueProjectKey(t, "W")), s: releaseOneSessionID()}
		target := "session:" + posts.s
		posts.edited = releaseOneIssueMessage(t, base, issue, "The base's first text.", target, nil)
		requireReleaseOneDeliveredOnce(t, roll, posts.edited, posts.s, releaseOneRelayWait, "the message release 1 edits "+when)
		requireReleaseOneStatus(t, "release 1's edit "+when, releaseOneCall(t, head, http.MethodPatch, "/api/v1/comments/"+posts.edited,
			map[string]any{"body": "Release 1 writes " + posts.stem + ".\n\nAnd a second paragraph."}, asReleaseOnePerson()), http.StatusOK)
		var block string
		releaseOneScan(t, roll.database, "read the first block of release 1's text",
			`select block_id from comment_blocks where comment_id = $1::uuid and position = 0`, []any{posts.edited}, &block)
		posts.quoting = releaseOneID(t, "release 1's reply that quotes its text "+when, releaseOneCall(t, head, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "A reply that quotes the edit.", "reply_to": posts.edited, "reply_to_block": block, "quote": posts.stem,
		}, asReleaseOnePerson()), http.StatusCreated)

		posts.answered = releaseOneDirectMessage(t, base, posts.s, "Which of the two?", "steer", nil)
		requireReleaseOneDeliveredOnce(t, roll, posts.answered, posts.s, releaseOneRelayWait, "the message release 1 stores an answer to "+when)
		requireReleaseOneStatus(t, "S's answer on release 1 "+when, releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+posts.answered+"/direct-replies",
			releaseOneSessionAnswer(posts.s, "The first.", 1), agentBearer()), http.StatusCreated)
		attempt := releaseOneAttemptOf(t, roll.database, posts.answered, target, 1)
		if attempt.Reply == nil {
			t.Fatalf("%s: the attempt of %s holds no answer of S: %+v", when, posts.answered, attempt)
		}
		posts.answer = *attempt.Reply
		requireReleaseOneStatus(t, "alice's dismissal on release 1 "+when, releaseOneCall(t, head, http.MethodPatch, "/api/v2/me/marks/message/"+posts.answered,
			map[string]any{"dismissed": true, "newest_reply": posts.answer, "unread_replies": []string{posts.answer}}, asReleaseOnePerson()), http.StatusOK)
		return posts
	}, func(base, head *dispatchProcess, when string, posts releaseOneChangedPosts) {
		commentSide := func() []string {
			return releaseOneStrings(t, roll.database, "read the comment side of "+posts.edited, `
				select 'body ' || body from comments where id = $1::uuid
				union all select 'block ' || block_id || ' ' || coalesce(position::text, 'gone') || ' ' || text_sha256 || ' ' || excerpt
				from comment_blocks where comment_id = $1::uuid
				order by 1`, posts.edited)
		}
		before := commentSide()
		releaseOneExec(t, roll.database, "owe the message an index", `update message_block_state set owed_at = now() where message_id = $1::uuid`, posts.edited)
		requireReleaseOneStatus(t, "S's answer that names a block of the message "+when, releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+posts.edited+"/reply",
			map[string]any{"actor": releaseOneSessionActor(posts.s), "attempt": 1, "body": "S answers the first text.", "in_reply_to_block": "b1"}, agentBearer()), http.StatusCreated)
		if owed := releaseOneCount(t, roll.database, "read what the message owes",
			`select count(*) from message_block_state where message_id = $1::uuid and owed_at is not null`, posts.edited); owed != 0 {
			t.Fatalf("%s: the base did not index %s again, so the row proves nothing of an index", when, posts.edited)
		}
		requireReleaseOneStatus(t, "the base's Retry of the message "+when, releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+posts.edited+"/deliveries",
			map[string]any{"delivery": "aside"}, asReleaseOnePerson()), http.StatusCreated)
		processes := map[string]*dispatchProcess{"the base": base}
		if head != nil {
			processes["release 1"] = head
		}
		mark := "/api/v2/me/marks/thread/" + posts.edited
		read := requireReleaseOneStatus(t, "alice's mark on the message's thread on the base "+when, releaseOneCall(t, base, http.MethodGet, mark, nil, asReleaseOnePerson()), http.StatusOK)
		var thread struct {
			Version int64 `json:"version"`
		}
		if err := json.Unmarshal(read.body, &thread); err != nil {
			t.Fatalf("%s: decode alice's mark on the thread of %s: %v: %s", when, posts.edited, err, read)
		}
		requireReleaseOneStatus(t, "alice's dismissal of the message's thread on the base "+when, releaseOneCall(t, base, http.MethodPatch, mark,
			map[string]any{"dismissed": true, "version": thread.Version}, asReleaseOnePerson()), http.StatusOK)
		for name, process := range processes {
			if answer := releaseOneCall(t, process, http.MethodGet, mark, nil, asReleaseOnePerson()); !strings.Contains(string(answer.body), `"dismissed":true`) {
				t.Errorf("%s: after the base's dismissal %s answers alice's mark on the thread of %s with %s, want it dismissed", when, name, posts.edited, answer)
			}
		}
		if after := commentSide(); !slices.Equal(after, before) {
			t.Errorf("%s: the base's index, answer, attempt and dismissal changed the comment's text or blocks:\nbefore: %q\nafter: %q", when, before, after)
		}

		requireReleaseOneStatus(t, "the base's edit "+when, releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+posts.edited,
			map[string]any{"body": "The base's last text."}, asReleaseOnePerson()), http.StatusOK)
		var body string
		var kept int
		releaseOneScan(t, roll.database, "read the comment after the base's edit", `
			select body, (select count(*) from post_body_history h where h.comment_id = c.id and h.body like '%' || $2 || '%')
			from comments c where id = $1::uuid`, []any{posts.edited, posts.stem}, &body, &kept)
		if body != "The base's last text." || kept != 1 {
			t.Errorf("%s: after the base's edit the comment holds %q and its history %d rows of release 1's text, want the base's text and one row", when, body, kept)
		}

		requireReleaseOneStatus(t, "the base's delete "+when, releaseOneCall(t, base, http.MethodDelete, "/api/v1/messages/"+posts.edited, nil, asReleaseOnePerson()), http.StatusOK)
		for name, process := range processes {
			for _, path := range []string{
				"/api/v1/comments/" + posts.edited, "/api/v1/comments/" + posts.edited + "/history", "/api/v1/comments/" + posts.edited + "/blocks",
				"/api/v1/messages/" + posts.edited, "/api/v1/messages/" + posts.edited + "/history", "/api/v1/messages/" + posts.edited + "/blocks",
				"/api/v1/comments/" + posts.quoting, "/api/v1/issues/" + roll.issue + "/comments", "/api/v1/issues/" + roll.issue + "/messages",
			} {
				answer := releaseOneCall(t, process, http.MethodGet, path, nil, asReleaseOnePerson())
				if answer.status >= http.StatusInternalServerError || strings.Contains(string(answer.body), posts.stem) {
					t.Errorf("%s: after the base's delete %s answers GET %s with release 1's text or an error: %s", when, name, path, answer)
				}
			}
			if hit, found := releaseOneFound(releaseOneSearch(t, process, posts.stem, releaseOnePersonReader()), posts.edited); found {
				t.Errorf("%s: after the base's delete %s's search finds release 1's text: %+v", when, name, hit)
			}
		}
		requireReleaseOneNoDeletedText(t, roll, base, roll.issue, posts.edited, posts.stem, when+", the post release 1 edited and the base deleted")

		second := releaseOneID(t, "S's second answer, on the base, "+when, releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+posts.answered+"/reply",
			releaseOneSessionAnswer(posts.s, "The second.", 1), agentBearer()), http.StatusCreated)
		if attempt := releaseOneAttemptOf(t, roll.database, posts.answered, "session:"+posts.s, 1); attempt.Reply == nil || *attempt.Reply != posts.answer {
			t.Errorf("%s: after the second answer the attempt holds %+v, want the first answer %s", when, attempt, posts.answer)
		}
		if replies := releaseOneCount(t, roll.database, "count the second answer among the replies",
			`select count(*) from comments where id = $1::uuid and reply_to = $2::uuid and body = 'The second.'`, second, posts.answered); replies != 1 {
			t.Errorf("%s: the second answer %s is %d replies of %s, want one", when, second, replies, posts.answered)
		}
		if dismissed := releaseOneCount(t, roll.database, "read the dismissal",
			`select count(*) from user_agent_comment_thread_dismissed where comment_id = $1::uuid`, posts.answered); dismissed != 0 {
			t.Errorf("%s: S's answer on the base left the conversation %s dismissed", when, posts.answered)
		}
	})
}

// ───── (3) a release-1 delete reads on the base as its own ──────────────────

// releaseOneDeletedMessage is one message of the base that holds the word stem, to session, its attempt
// pending after a send that the listener turned away.
type releaseOneDeletedMessage struct {
	id, stem, session string
}

// releaseOneDeletedPair is two such messages: deleted, which release 1 deleted, and own, which the base
// deleted. resume lets their sends through.
type releaseOneDeletedPair struct {
	deleted, own releaseOneDeletedMessage
	resume       func()
}

var releaseOneTimestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT[0-9:.]+(?:Z|[+-]\d\d:\d\d)`)

// releaseOneDeleteOwn is what the reads of two messages deleted alike still differ in: the id of a
// history row, which is a serial, and whether the message's blocks are indexed, which the base's own
// delete writes and a delete of release 1 leaves to the base's next index pass.
var releaseOneDeleteOwn = regexp.MustCompile(`"id":\d+|"indexed":(?:true|false)`)

// TestAReleaseOneDeleteReadsOnTheBaseAsItsOwn: the base writes and edits two messages, each to a
// session of its own, so a send of each is tried, and the listener turns both away. Release 1 deletes
// one and the base the other. Each read of the base, by id, of the history and of the blocks, at both
// versions, gives the first the answer it gives the second (but for releaseOneDeleteOwn), its search
// finds neither, and its events hold the first's word only where they hold the second's. Once the
// listener takes sends again, no build sends either.
//
// Production changes that fail it: a delete that stays on the comment, and the base reads the text;
// one that leaves the message's blocks' excerpts or its attempt pending, and the blocks' or the
// attempt's answers differ.
//
// If this test fails because it is brittle, delete it.
func TestAReleaseOneDeleteReadsOnTheBaseAsItsOwn(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	releaseOneRollAndRollback(t, roll, func(base, head *dispatchProcess, when string) releaseOneDeletedPair {
		issue := roll.makeIssue(t, base, "RDO")
		stem := "harebell" + strings.ToLower(uniqueProjectKey(t, "W"))
		pair := releaseOneDeletedPair{resume: roll.listener.failSends(func(string, string) bool { return true })}
		write := func(stem string) releaseOneDeletedMessage {
			session := releaseOneSessionID()
			post := releaseOneIssueMessage(t, base, issue, "A message of "+stem+".\n\nIts second paragraph.", "session:"+session, nil)
			// The relay stores the attempt's session before it tries the send.
			roll.listener.awaitArrival(t, releaseOneRelayWait, "the send of "+post, func(a releaseOneArrival) bool { return strings.HasPrefix(a.key, post) })
			requireReleaseOneStatus(t, "the base's edit of "+post, releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+post,
				map[string]any{"body": "An edited message of " + stem + ".\n\nIts second paragraph."}, asReleaseOnePerson()), http.StatusOK)
			return releaseOneDeletedMessage{id: post, stem: stem, session: session}
		}
		pair.deleted, pair.own = write(stem+"x"), write(stem+"y")
		requireReleaseOneStatus(t, "release 1's delete "+when, releaseOneCall(t, head, http.MethodDelete, "/api/v1/comments/"+pair.deleted.id, nil, asReleaseOnePerson()), http.StatusOK)
		requireReleaseOneStatus(t, "the base's delete "+when, releaseOneCall(t, base, http.MethodDelete, "/api/v1/messages/"+pair.own.id, nil, asReleaseOnePerson()), http.StatusOK)
		return pair
	}, func(base, _ *dispatchProcess, when string, pair releaseOneDeletedPair) {
		read := func(path string, post releaseOneDeletedMessage) string {
			answer := releaseOneCall(t, base, http.MethodGet, strings.ReplaceAll(path, "{id}", post.id), nil, asReleaseOnePerson())
			body := strings.NewReplacer(post.id, "{id}", post.stem, "{stem}", post.session, "{session}").Replace(string(answer.body))
			body = releaseOneDeleteOwn.ReplaceAllString(releaseOneTimestamp.ReplaceAllString(body, "{time}"), "{own}")
			return fmt.Sprintf("%d %s", answer.status, body)
		}
		for _, path := range []string{
			"/api/v1/messages/{id}", "/api/v1/messages/{id}/history", "/api/v1/messages/{id}/blocks", "/api/v2/messages/{id}", "/api/v2/messages/{id}/corrections",
		} {
			got, want := read(path, pair.deleted), read(path, pair.own)
			if got != want {
				t.Errorf("%s: the base answers GET %s of a message release 1 deleted\n%s\nand of one it deleted itself\n%s", when, path, got, want)
			}
			if strings.Contains(got, "{stem}") {
				t.Errorf("%s: the base's GET %s gives the text of a message release 1 deleted: %s", when, path, got)
			}
		}
		for _, stem := range []string{pair.deleted.stem, pair.own.stem} {
			if hits := releaseOneSearch(t, base, stem, releaseOnePersonReader()); len(hits) > 0 {
				t.Errorf("%s: the base's search for a deleted message's word %s finds %+v", when, stem, hits)
			}
		}
		events := string(requireReleaseOneStatus(t, "the base's events of the issue "+when, releaseOneCall(t, base, http.MethodGet,
			"/api/v1/issues/"+roll.issue+"/events", nil, asReleaseOnePerson()), http.StatusOK).body)
		if got, want := strings.Contains(events, pair.deleted.stem), strings.Contains(events, pair.own.stem); got != want {
			t.Errorf("%s: the base's events hold the word of the message release 1 deleted: %t, and of the one it deleted itself: %t", when, got, want)
		}

		pair.resume()
		for _, post := range []string{pair.deleted.id, pair.own.id} {
			releaseOneEndBackOff(t, roll.database, post)
		}
		releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the sweeps after the deletes "+when)
		for _, post := range []string{pair.deleted.id, pair.own.id} {
			if sends := roll.listener.sendsOf(post, ""); len(sends) > 0 {
				t.Errorf("%s: the attempt of the deleted message %s was sent: %+v", when, post, sends)
			}
		}
	})
}

// ───── (4) both builds number the attempts of a message alike ───────────────

// releaseOneNumbers is each attempt of post on side ("comment" or "message") as its number and mode.
func releaseOneNumbers(t *testing.T, database *store.Store, side, post string) []string {
	t.Helper()
	return releaseOneStrings(t, database, "read the attempts of "+post+" on the "+side+" side",
		`select attempt || ' ' || delivery from `+side+`_deliveries where `+side+`_id = $1::uuid order by attempt`, post)
}

func requireReleaseOneNumbers(t *testing.T, database *store.Store, post, when string, want ...string) {
	t.Helper()
	for _, side := range []string{"comment", "message"} {
		if got := releaseOneNumbers(t, database, side, post); !slices.Equal(got, want) {
			t.Errorf("%s: the %s %s holds the attempts %q, want %q", when, side, post, got, want)
		}
	}
}

// releaseOneRetry has alice retry the message post in mode on a process of the base (its message
// route) or, where target is set, of release 1 (the comment route), and answers the number.
func releaseOneRetry(t *testing.T, p *dispatchProcess, post, target, mode string) int {
	t.Helper()
	path, body := releaseOneRetryRequest(post, target, mode)
	return releaseOneAnsweredAttempt(t, requireReleaseOneStatus(t, "alice's Retry of "+post+" in "+mode,
		releaseOneCall(t, p, http.MethodPost, path, body, asReleaseOnePerson()), http.StatusCreated))
}

func releaseOneRetryRequest(post, target, mode string) (path string, body map[string]any) {
	if target == "" {
		return "/api/v1/messages/" + post + "/deliveries", map[string]any{"delivery": mode}
	}
	return "/api/v1/comments/" + post + "/deliveries", map[string]any{"delivery": mode, "target": target}
}

// requireReleaseOneLaterAttemptRefused has insert write an attempt of post in a transaction that
// stays open, as the other build opens one, sends p alice's Retry of post in mode, commits the
// transaction once p's own insert waits for it, and requires p's answer to be an error.
func requireReleaseOneLaterAttemptRefused(t *testing.T, roll *releaseOneRoll, what, insert string, args []any, p *dispatchProcess, post, target, mode string) {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := roll.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the first attempt: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, insert, args...); err != nil {
		t.Fatalf("%s: write the first attempt: %v", what, err)
	}
	path, input := releaseOneRetryRequest(post, target, mode)
	body, header := jsonBody(t, input), asReleaseOnePerson()
	header.Set("Content-Type", "application/json")
	answers := make(chan httpAnswer, 1)
	go func() {
		answer, err := p.trySend(http.MethodPost, path, body, header)
		if err != nil {
			answer = httpAnswer{body: []byte(err.Error())}
		}
		answers <- answer
	}()
	testwait.Until(t, what+": the later attempt to wait for the first", func() (int, bool) {
		waiting := releaseOneCount(t, roll.database, "count the attempts that wait", `
			select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%insert into %_deliveries%'`)
		return waiting, waiting > 0
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("%s: commit the first attempt: %v", what, err)
	}
	if answer := testwait.Receive(t, what, answers); answer.status < http.StatusBadRequest {
		t.Errorf("%s: the later attempt answered %s, want an error", what, answer)
	}
}

// TestBothBuildsNumberTheAttemptsOfAMessageAlike: while the base holds the publisher, each build in
// turn retries one message of the base, each in a mode not used yet; both sides hold the attempts 1,
// 2 and 3, the base sends its own and leaves release 1's pending, though its claim has lapsed. The
// one that the base's later attempt overtook can be settled unsent by then: the two builds share the
// lease of the delivery sweep, so a sweep of release 1 can come first. Where one build opens an
// attempt while the other's of the same number is not committed yet, the later caller gets an error
// and nothing of its attempt is stored, whichever build it is. Release 1, once
// it holds the publisher, sends its attempt that waited, and settles unsent the one that the base's
// later, delivered attempt overtook. After a rollback the base's next attempt takes the next number.
//
// Production changes that fail it: a bridge that carries no attempt to the message side, and the
// base numbers its own 2; one that updates the row it finds under the number, and the later caller
// is answered 201 while the first attempt is lost.
//
// If this test fails because it is brittle, delete it.
func TestBothBuildsNumberTheAttemptsOfAMessageAlike(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	s := releaseOneSessionID()
	target := "session:" + s
	posts := map[string]string{}
	for _, name := range []string{"overtaken", "waiting", "raced"} {
		posts[name] = releaseOneDirectMessage(t, base, s, "The "+name+" message.", "steer", nil)
		requireReleaseOneDeliveredOnce(t, roll, posts[name], s, releaseOneOnTime, "the "+name+" message")
	}
	overtaken, waiting, raced := posts["overtaken"], posts["waiting"], posts["raced"]
	// Each message was written in steer, the mode that release 1's key of its attempt 2 names.
	retryKey := func(post string) string { return model.CommentMentionIdempotencyKey(post, target, "steer", 2) }

	for _, post := range []string{overtaken, waiting} {
		if number := releaseOneRetry(t, head, post, target, "aside"); number != 2 {
			t.Errorf("release 1 numbered its Retry of %s %d, want 2", post, number)
		}
	}
	if number := releaseOneRetry(t, base, overtaken, "", "btw"); number != 3 {
		t.Errorf("the base numbered its Retry of %s %d, want 3", overtaken, number)
	}
	requireReleaseOneNumbers(t, roll.database, overtaken, "after each build's Retry", "1 steer", "2 aside", "3 btw")
	requireReleaseOneNumbers(t, roll.database, waiting, "after release 1's Retry", "1 steer", "2 aside")
	roll.listener.awaitSends(t, overtaken, 2, releaseOneOnTime, "the base's own attempt 3")
	ageReleaseOneAttempts(t, roll.database, overtaken, waiting)
	releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the base's sweeps over release 1's attempts")
	for _, post := range []string{overtaken, waiting} {
		attempt := releaseOneAttemptOf(t, roll.database, post, target, 2)
		settled := post == overtaken && attempt.State == model.DeliveryStateFailed
		if attempt.State != model.DeliveryStatePending && !settled {
			t.Errorf("while the base held the publisher release 1's attempt 2 of %s became %+v, want it pending", post, attempt)
		}
		for _, send := range roll.listener.sendsOf(post, "") {
			if send.key == retryKey(post) {
				t.Errorf("while the base held the publisher release 1's attempt 2 of %s was sent: %+v", post, send)
			}
		}
	}

	requireReleaseOneLaterAttemptRefused(t, roll, "release 1's Retry while the base's attempt 2 is open", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
		values ($1::uuid, 2, 'aside', $2, 'pending', now(), '{"kind":"user","id":"alice"}')`, []any{raced, s}, head, raced, target, "btw")
	requireReleaseOneNumbers(t, roll.database, raced, "after release 1's refused Retry", "1 steer", "2 aside")
	requireReleaseOneLaterAttemptRefused(t, roll, "the base's Retry while release 1's attempt 3 is open", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, requested_by)
		values ($1::uuid, 'session:' || $2, 3, 'btw', $2, 'pending', now(), '{"kind":"user","id":"alice"}')`, []any{raced, s}, base, raced, "", "steer")
	requireReleaseOneNumbers(t, roll.database, raced, "after the base's refused Retry", "1 steer", "2 aside", "3 btw")
	if intents := releaseOneCount(t, roll.database, "count the intents of the refused attempts",
		`select count(*) from delivery_intents where post_id = $1::uuid and attempt > 1`, raced); intents != 0 {
		t.Errorf("the refused attempts of %s left %d intents, want none", raced, intents)
	}
	releaseOneExec(t, roll.database, "settle the attempts the test opened", `
		update message_deliveries set state = 'sent' where message_id = $1::uuid and state = 'pending'`, raced)
	roll.markPhase(t, "the base holding the publisher")

	stop(t, base)
	awaitReleaseOnePublisher(t, head, "release 1")
	sent := roll.listener.awaitSends(t, waiting, 2, releaseOneRelayWait, "release 1's attempt that waited")
	if last := sent[len(sent)-1]; last.sender != releaseOneHeadSender || last.key != retryKey(waiting) {
		t.Errorf("the attempt of %s that waited was sent by %s under %s, want release 1 under %s", waiting, last.sender, last.key, retryKey(waiting))
	}
	settled := awaitReleaseOneAttempt(t, roll.database, overtaken, 2, "release 1 to settle its overtaken attempt",
		func(a releaseOneAttempt) bool { return a.State != model.DeliveryStatePending })
	if settled.State != model.DeliveryStateFailed {
		t.Errorf("release 1 settled the overtaken attempt of %s %+v, want failed", overtaken, settled)
	}
	for _, send := range roll.listener.sendsOf(overtaken, "") {
		if send.key == retryKey(overtaken) {
			t.Errorf("release 1 sent the overtaken attempt of %s: %+v", overtaken, send)
		}
	}
	roll.markPhase(t, "release 1 holding the publisher")

	stop(t, head)
	base = roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base after the rollback")
	if number := releaseOneRetry(t, base, waiting, "", "btw"); number != 3 {
		t.Errorf("after the rollback the base numbered its Retry of %s %d, want 3", waiting, number)
	}
	requireReleaseOneNumbers(t, roll.database, waiting, "after the rollback", "1 steer", "2 aside", "3 btw")
	roll.listener.awaitSends(t, waiting, 3, releaseOneOnTime, "the base's attempt after the rollback")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestEachWayTheBaseOpensAnAttemptWorksOnItsOwnPost: the base opens an attempt in five ways, by a new
// message, a message Retry, a broadcast, a comment with a mention or an edit that adds one, and a
// comment Retry. Each, on a post of the base's own beside release 1, is answered and sent, and
// release 1 reads its attempt. The base's comment Retry on the comment of its message on the issue
// opens the next attempt on both sides, which the base leaves pending, though its claim has lapsed,
// and release 1 sends once it holds the publisher.
//
// Production changes that fail it: a trigger that refuses an attempt for the reason the base inserts
// it, and the write answers 500; one that carries no attempt of a comment to its message, and the
// message side lacks the attempt that waits.
//
// If this test fails because it is brittle, delete it.
func TestEachWayTheBaseOpensAnAttemptWorksOnItsOwnPost(t *testing.T) {
	t.Parallel()
	testEachWayTheBaseOpensAnAttempt(t, false)
}

// TestEachWayTheBaseOpensAnAttemptWorksAfterARollback: release 1 served and stopped, and the base
// alone opens an attempt in each of the five ways, with the same outcome. Release 1 sends the attempt
// that the base opened on the comment of its message once it serves again.
//
// If this test fails because it is brittle, delete it.
func TestEachWayTheBaseOpensAnAttemptWorksAfterARollback(t *testing.T) {
	t.Parallel()
	testEachWayTheBaseOpensAnAttempt(t, true)
}

func testEachWayTheBaseOpensAnAttempt(t *testing.T, rollback bool) {
	t.Helper()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	var base, head *dispatchProcess
	if rollback {
		head = roll.startHead(t)
		awaitReleaseOnePublisher(t, head, "release 1")
		stop(t, head)
		base = roll.startBase(t)
		awaitReleaseOnePublisher(t, base, "the base after the rollback")
	} else {
		base = roll.startBase(t)
		awaitReleaseOnePublisher(t, base, "the base")
		head = roll.startHead(t)
	}
	issue := roll.makeIssue(t, base, "RFW")
	first, second, third, added := releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID()

	message := releaseOneIssueMessage(t, base, issue, "A new message.", "session:"+first, nil)
	requireReleaseOneDeliveredOnce(t, roll, message, first, releaseOneOnTime, "the base's new message")
	if number := releaseOneRetry(t, base, message, "", "aside"); number != 2 {
		t.Errorf("the base numbered its message Retry %d, want 2", number)
	}
	roll.listener.awaitSends(t, message, 2, releaseOneOnTime, "the base's message Retry")

	_, copies := releaseOneBroadcast(t, base, "A broadcast.", second)
	requireReleaseOneDeliveredOnce(t, roll, copies[second], second, releaseOneOnTime, "the base's broadcast")

	comment := releaseOneMention(t, base, issue, "A comment with a mention.", "session:"+third)
	requireReleaseOneDeliveredOnce(t, roll, comment, third, releaseOneOnTime, "the base's mention")
	if number := releaseOneRetry(t, base, comment, "session:"+third, "aside"); number != 2 {
		t.Errorf("the base numbered its comment Retry %d, want 2", number)
	}
	roll.listener.awaitSends(t, comment, 2, releaseOneOnTime, "the base's comment Retry")
	requireReleaseOneStatus(t, "the base's edit that adds a mention", releaseOneCall(t, base, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "A comment with a mention, and [another](dispatch://agent/" + added + ")."}, asReleaseOnePerson()), http.StatusOK)
	requireReleaseOneDeliveredOnce(t, roll, comment, added, releaseOneOnTime, "the mention the base's edit adds")

	for _, want := range []struct {
		post, target string
		attempt      int
	}{
		{message, "session:" + first, 1}, {message, "session:" + first, 2}, {copies[second], "session:" + second, 1},
		{comment, "session:" + third, 1}, {comment, "session:" + third, 2}, {comment, "session:" + added, 1},
	} {
		releaseOneAttemptOf(t, roll.database, want.post, want.target, want.attempt)
	}
	requireReleaseOneNumbers(t, roll.database, message, "after the base's Retry", "1 steer", "2 aside")
	requireReleaseOneNumbers(t, roll.database, copies[second], "after the base's broadcast", "1 steer")

	target := "session:" + first
	if number := releaseOneRetry(t, base, message, target, "btw"); number != 3 {
		t.Errorf("the base numbered its Retry on the comment of its message %d, want 3", number)
	}
	requireReleaseOneNumbers(t, roll.database, message, "after the base's Retry on its comment", "1 steer", "2 aside", "3 btw")
	ageReleaseOneAttempts(t, roll.database, message)
	releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the base's sweeps over its Retry on the comment of its message")
	if attempt := releaseOneAttemptOf(t, roll.database, message, target, 3); attempt.State != model.DeliveryStatePending {
		t.Errorf("while the base held the publisher its attempt on the comment of its message became %+v, want it pending", attempt)
	}
	if sends := roll.listener.sendsOf(message, ""); len(sends) != 2 {
		t.Errorf("while the base held the publisher the message had %d sends, want the two of its own attempts: %+v", len(sends), sends)
	}
	stop(t, base)
	if rollback {
		head = roll.startHead(t)
	}
	awaitReleaseOnePublisher(t, head, "release 1")
	sent := roll.listener.awaitSends(t, message, 3, releaseOneRelayWait, "the attempt the base opened on the comment of its message")
	if last := sent[len(sent)-1]; last.sender != releaseOneHeadSender || last.duplicate {
		t.Errorf("the attempt the base opened on the comment of its message was sent as %+v, want release 1 to send it and the session to take it", last)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (5) a rollback sends none of release 1's Retries again ───────────────

// releaseOneStoredMessage writes alice's message of body as the base's writer leaves one: on issue
// where that is set, and to session where that is set, its attempt 1 sent and not taken. It answers
// the message's id.
func releaseOneStoredMessage(t *testing.T, database *store.Store, issue, session, body string) string {
	t.Helper()
	var id string
	releaseOneScan(t, database, "write a stored message", `
		insert into messages (issue_key, author, body, target)
		values (nullif($1, ''), '{"kind":"user","id":"alice","proven":true}', $3, 'session:' || nullif($2, ''))
		returning id::text`, []any{issue, session, body}, &id)
	if session != "" {
		releaseOneExec(t, database, "write the stored message's attempt", `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			values ($1::uuid, 1, 'steer', $2, 'sent', '{"kind":"user","id":"alice","proven":true}')`, id, session)
	}
	return id
}

// requireReleaseOneTakeRefused requires p, a base process, to refuse session's take of attempt 2 of
// the message post with code.
func requireReleaseOneTakeRefused(t *testing.T, p *dispatchProcess, post, session, code, what string) {
	t.Helper()
	answer := releaseOneCall(t, p, http.MethodPost, "/api/v1/messages/"+post+"/deliveries/2/accept",
		map[string]any{"actor": releaseOneSessionActor(session)}, agentBearer())
	if answer.status != http.StatusConflict || answer.code() != code {
		t.Errorf("the base answered the take of %s %s, want 409 %s", what, answer, code)
	}
}

// TestARollbackSendsNoRetryOfReleaseOneAgain: on release 1 alice retries two old direct messages that
// no session took, one of them a command. The session takes the command at once and a Stop withdraws
// the other; release 1 then writes a direct post and adds a mention to an old message by an edit,
// whose sends the listener turns away, and stops. The base, alone, sends none of the four, though
// their claims lapsed, fails none, reads the command taken and the other withdrawn, and refuses a
// take of the command, and of the other once its minute has passed. Release 1, serving again, sends
// each attempt that waited once.
//
// The base has no rule that refuses a take of a withdrawn attempt: it refuses this one for its age.
//
// Production change that fails it: a bridge that carries no take to the message side, and the base
// answers the take of the command 200, so it runs again.
//
// If this test fails because it is brittle, delete it.
func TestARollbackSendsNoRetryOfReleaseOneAgain(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	issue := roll.makeIssue(t, head, "RRS")
	s, named := releaseOneSessionID(), releaseOneSessionID()
	target := "session:" + s
	command := releaseOneStoredMessage(t, roll.database, "", s, "/model opus")
	stopped := releaseOneStoredMessage(t, roll.database, "", s, "Look at the second log.")
	old := releaseOneStoredMessage(t, roll.database, issue, "", "An old message on the issue.")

	for _, post := range []string{command, stopped} {
		if number := releaseOneRetry(t, head, post, target, "aside"); number != 2 {
			t.Errorf("release 1 numbered its Retry of %s %d, want 2", post, number)
		}
		requireReleaseOneDeliveredOnce(t, roll, post, s, releaseOneOnTime, "release 1's Retry of an old message")
	}
	requireReleaseOneStatus(t, "S's take of the command", releaseOneCall(t, head, http.MethodPut, "/api/v2/comments/"+command+"/deliveries/2/state",
		map[string]any{"state": "accepted", "actor": releaseOneSessionActor(s)}, agentBearer()), http.StatusOK)
	releaseOneStop(t, roll, s, stopped)
	requireReleaseOneStatus(t, "alice's Stop on release 1", releaseOneCall(t, head, http.MethodPost, "/api/v2/agents/"+s+"/interrupts",
		map[string]any{"turn_id": "turn-1"}, asReleaseOnePerson()), http.StatusOK)

	resume := roll.listener.failSends(func(sender, _ string) bool { return sender == releaseOneHeadSender })
	direct := releaseOneDirectPost(t, head, s, "A direct post that waits.", "steer", nil)
	requireReleaseOneStatus(t, "release 1's edit that adds a mention", releaseOneCall(t, head, http.MethodPatch, "/api/v1/comments/"+old,
		map[string]any{"body": "An old message on the issue, for [another](dispatch://agent/" + named + ")."}, asReleaseOnePerson()), http.StatusOK)
	testwait.Until(t, "release 1 to try the direct post and the added mention", func() (int, bool) {
		tried := releaseOneCount(t, roll.database, "count the tried intents", `
			select count(*) from delivery_intents where post_id = any($1::uuid[]) and state = 'pending' and attempt_count > 0`, []string{direct, old})
		return tried, tried == 2
	})
	stop(t, head)
	resume()
	roll.markPhase(t, "release 1's Retries")

	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base after the rollback")
	ageReleaseOneAttempts(t, roll.database, command, stopped, direct, old)
	releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the base's sweeps over release 1's attempts")
	for _, post := range []string{command, stopped, direct, old} {
		if sends := roll.listener.sendsOf(post, releaseOneBaseSender); len(sends) > 0 {
			t.Errorf("the base sent release 1's attempt of %s: %+v", post, sends)
		}
	}
	requireReleaseOneNoFailedAttempt(t, roll.database, "with the base alone", command, stopped, direct, old)
	if marks := releaseOneStrings(t, roll.database, "read the take and the withdrawal on the message side", `
		select case when message_id = $1::uuid then 'command' else 'stopped' end ||
		       case when accepted_at is null then '' else ' taken' end || case when withdrawn_at is null then '' else ' withdrawn' end
		from message_deliveries where message_id in ($1::uuid, $2::uuid) and attempt = 2 order by 1`, command, stopped); !slices.Equal(marks, []string{"command taken", "stopped withdrawn"}) {
		t.Errorf("the message side reads release 1's attempts as %q, want the command taken and the other withdrawn", marks)
	}
	requireReleaseOneTakeRefused(t, base, command, s, "ACCEPT_ALREADY_ACCEPTED", "the command S took on release 1")
	releaseOneExec(t, roll.database, "put the withdrawn attempt past the take's minute",
		`update message_deliveries set created_at = created_at - interval '2 minutes' where message_id = $1::uuid and attempt = 2`, stopped)
	requireReleaseOneTakeRefused(t, base, stopped, s, "ACCEPT_STALE", "the message a Stop withdrew on release 1")
	stop(t, base)
	roll.markPhase(t, "the base alone")

	for _, post := range []string{direct, old} {
		releaseOneEndBackOff(t, roll.database, post)
	}
	head = roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1 again")
	requireReleaseOneDeliveredOnce(t, roll, direct, s, releaseOneRelayWait, "the direct post that waited")
	requireReleaseOneDeliveredOnce(t, roll, old, named, releaseOneRelayWait, "the added mention that waited")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestABaseRetryTakesAWaitingRetryOfReleaseOneOver: release 1's Retry of an old message waits, since
// the listener turned its send away, when release 1 stops. Alice's Retry in the same mode on the
// base is that attempt again: both sides hold it once, under its number, and it goes on waiting,
// also once the base's claim on it lapsed. Release 1, serving again, sends it once and leaves no
// intent of it pending, though each build committed one. Her Retry in another mode on the base goes
// out: it fails the attempt that waits, as one another mode overtook, and the base sends attempt 3.
//
// Production changes that fail it: a bridge that carries no attempt to the message side, and the
// base opens a second attempt 2 and sends it; one that carries no claim, and the attempt release 1
// reads is not the one the base took; a relay that sends each intent of one attempt, and the
// session is asked twice.
//
// If this test fails because it is brittle, delete it.
func TestABaseRetryTakesAWaitingRetryOfReleaseOneOver(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	s, elsewhere := releaseOneSessionID(), releaseOneSessionID()
	post := releaseOneStoredMessage(t, roll.database, "", s, "Look at the third log.")
	other := releaseOneStoredMessage(t, roll.database, "", elsewhere, "Look at the fourth log.")

	resume := roll.listener.failSends(func(sender, _ string) bool { return sender == releaseOneHeadSender })
	for retried, session := range map[string]string{post: s, other: elsewhere} {
		if number := releaseOneRetry(t, head, retried, "session:"+session, "aside"); number != 2 {
			t.Errorf("release 1 numbered its Retry of %s %d, want 2", retried, number)
		}
	}
	testwait.Until(t, "release 1 to try its Retries", func() (int, bool) {
		tried := releaseOneCount(t, roll.database, "count the tried intents", `
			select count(*) from delivery_intents where post_id = any($1::uuid[]) and state = 'pending' and attempt_count > 0`, []string{post, other})
		return tried, tried == 2
	})
	stop(t, head)
	resume()
	roll.markPhase(t, "release 1's Retries")

	requireWaiting := func(when string) {
		t.Helper()
		requireReleaseOneNumbers(t, roll.database, post, when, "1 steer", "2 aside")
		if waiting := releaseOneStrings(t, roll.database, "read the attempt that waits on both sides", `
			select 'comment ' || state from comment_deliveries where comment_id = $1::uuid and attempt = 2
			union all select 'message ' || state from message_deliveries where message_id = $1::uuid and attempt = 2
			order by 1`, post); !slices.Equal(waiting, []string{"comment pending", "message pending"}) {
			t.Errorf("%s: attempt 2 of %s reads %q, want it pending on both sides", when, post, waiting)
		}
		if sends := roll.listener.sendsOf(post, ""); len(sends) > 0 {
			t.Errorf("%s: the attempt that waits was sent: %+v", when, sends)
		}
	}
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base after the rollback")
	ageReleaseOneAttempts(t, roll.database, post)
	if number := releaseOneRetry(t, base, post, "", "aside"); number != 2 {
		t.Errorf("the base numbered its Retry of the attempt that waits %d, want 2", number)
	}
	requireWaiting("after the base's Retry")
	requireReleaseOneOtherModeGoesOut(t, roll, base, other, elsewhere, "of an attempt release 1 tried")
	ageReleaseOneAttempts(t, roll.database, post)
	releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the base's sweeps over the attempt it took over")
	requireWaiting("after the base's sweeps")
	stop(t, base)
	roll.markPhase(t, "the base's Retry")

	releaseOneEndBackOff(t, roll.database, post)
	head = roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1 again")
	requireReleaseOneDeliveredOnce(t, roll, post, s, releaseOneRelayWait, "the Retry that waited")
	testwait.Until(t, "each intent of the attempt to settle", func() (int, bool) {
		pending := releaseOneCount(t, roll.database, "count the pending intents",
			`select count(*) from delivery_intents where post_id = $1::uuid and state = 'pending'`, post)
		return pending, pending == 0
	})
	if sends := roll.listener.sendsOf(post, ""); len(sends) != 1 || sends[0].sender != releaseOneHeadSender {
		t.Errorf("the attempt that waited was sent as %+v, want one send by release 1", sends)
	}
	requireReleaseOneNumbers(t, roll.database, post, "after release 1's send", "1 steer", "2 aside")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// requireReleaseOneOtherModeGoesOut has alice retry post in btw on base while release 1's Retry in
// aside, attempt 2, waits with its claim lapsed, and requires the base to fail attempt 2 on both sides
// and to send attempt 3 to session once.
func requireReleaseOneOtherModeGoesOut(t *testing.T, roll *releaseOneRoll, base *dispatchProcess, post, session, what string) {
	t.Helper()
	ageReleaseOneAttempts(t, roll.database, post)
	if number := releaseOneRetry(t, base, post, "", "btw"); number != 3 {
		t.Errorf("the base numbered its Retry in another mode %s %d, want 3", what, number)
	}
	requireReleaseOneDeliveredOnce(t, roll, post, session, releaseOneOnTime, "the base's Retry in another mode "+what)
	if sends := roll.listener.sendsOf(post, ""); len(sends) != 1 || sends[0].sender != releaseOneBaseSender {
		t.Errorf("the Retry in another mode %s was sent as %+v, want one send by the base", what, sends)
	}
	requireReleaseOneNumbers(t, roll.database, post, "after the Retry in another mode "+what, "1 steer", "2 aside", "3 btw")
	if overtaken := releaseOneStrings(t, roll.database, "read the attempt another mode overtook", `
		select 'comment ' || state from comment_deliveries where comment_id = $1::uuid and attempt = 2
		union all select 'message ' || state from message_deliveries where message_id = $1::uuid and attempt = 2
		order by 1`, post); !slices.Equal(overtaken, []string{"comment failed", "message failed"}) {
		t.Errorf("after the Retry in another mode %s attempt 2 reads %q, want it failed on both sides", what, overtaken)
	}
}

// TestABaseRetryOfARetryReleaseOneNeverTried: alice retries old messages on release 1 while the base
// holds the publisher, so nobody tries those attempts, since the base leaves them to release 1. Her
// Retry in another mode on the base, a minute later, goes out at once as attempt 3, with release 1
// serving beside it and stopped. Her Retry in the same mode is the attempt that waits: it opens none,
// sends nothing and names no session on the comment, so release 1, serving again, finds the target as
// it is then. The listener takes the one to a session that is gone and hands it to the agent's daemon;
// the one to a role reaches the session that holds the role by then, and not the holder before it.
//
// Production changes that fail it: a bridge that gives an untried attempt on a session no session on
// the message side, and the base takes it over in the new mode and waits; a copy back that names a
// session on an attempt that waits.
//
// If this test fails because it is brittle, delete it.
func TestABaseRetryOfARetryReleaseOneNeverTried(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)

	s, before, after := releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID()
	role := "r-rnt-" + strings.ToLower(uniqueProjectKey(t, "R"))
	roll.listener.setRole(role, before)
	beside := releaseOneStoredMessage(t, roll.database, "", s, "Look at the fifth log.")
	stopped := releaseOneStoredMessage(t, roll.database, "", s, "Look at the sixth log.")
	toSession := releaseOneStoredMessage(t, roll.database, "", s, "Look at the seventh log.")
	var toRole string
	releaseOneScan(t, roll.database, "write a stored message to the role", `
		insert into messages (author, body, target)
		values ('{"kind":"user","id":"alice","proven":true}', 'Look at the eighth log.', 'role:' || $1) returning id::text`, []any{role}, &toRole)
	releaseOneExec(t, roll.database, "write the stored role message's attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1::uuid, 1, 'steer', $2, 'sent', '{"kind":"user","id":"alice","proven":true}')`, toRole, before)
	posts := []string{beside, stopped, toSession, toRole}
	for _, post := range posts {
		target := "session:" + s
		if post == toRole {
			target = "role:" + role
		}
		if number := releaseOneRetry(t, head, post, target, "aside"); number != 2 {
			t.Errorf("release 1 numbered its Retry of %s %d, want 2", post, number)
		}
	}
	roll.markPhase(t, "release 1's Retries")

	requireReleaseOneOtherModeGoesOut(t, roll, base, beside, s, "with release 1 beside the base")
	stop(t, head)
	requireReleaseOneOtherModeGoesOut(t, roll, base, stopped, s, "with release 1 stopped")

	waiting := []string{toSession, toRole}
	ageReleaseOneAttempts(t, roll.database, waiting...)
	for _, post := range waiting {
		if number := releaseOneRetry(t, base, post, "", "aside"); number != 2 {
			t.Errorf("the base numbered its Retry of the attempt of %s that waits %d, want 2", post, number)
		}
	}
	ageReleaseOneAttempts(t, roll.database, waiting...)
	releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the base's sweeps over the attempts that wait")
	for _, post := range waiting {
		requireReleaseOneNumbers(t, roll.database, post, "after the base's Retry in the same mode", "1 steer", "2 aside")
		if sends := roll.listener.sendsOf(post, ""); len(sends) > 0 {
			t.Errorf("the attempt of %s that waits was sent: %+v", post, sends)
		}
		if sides := releaseOneStrings(t, roll.database, "read the attempt that waits", `
			select state || ' on ' || coalesce(session_id, 'no session') from comment_deliveries where comment_id = $1::uuid and attempt = 2`,
			post); !slices.Equal(sides, []string{"pending on no session"}) {
			t.Errorf("the comment %s reads the attempt that waits as %q, want it pending on no session", post, sides)
		}
	}
	roll.listener.setHandedOff(s)
	roll.listener.setRole(role, after)
	stop(t, base)
	roll.markPhase(t, "the base's Retries")

	for _, post := range waiting {
		releaseOneEndBackOff(t, roll.database, post)
	}
	head = roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1 again")
	requireReleaseOneDeliveredOnce(t, roll, toSession, s, releaseOneRelayWait, "the Retry on a session that was replaced")
	requireReleaseOneDeliveredOnce(t, roll, toRole, after, releaseOneRelayWait, "the Retry on a role whose holder was replaced")
	for _, post := range waiting {
		settled := awaitReleaseOneAttempt(t, roll.database, post, 2, "release 1 to settle the Retry",
			func(a releaseOneAttempt) bool { return a.State != model.DeliveryStatePending })
		if settled.State != model.DeliveryStateSent {
			t.Errorf("release 1 settled the Retry of %s %+v, want sent", post, settled)
		}
		if sends := roll.listener.sendsOf(post, ""); len(sends) != 1 || sends[0].sender != releaseOneHeadSender {
			t.Errorf("the Retry of %s that waited was sent as %+v, want one send by release 1", post, sends)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// ───── (7) a failed mention of release 1 leaves the session its copy ────────

// TestAFailedMentionOfReleaseOneLeavesTheSessionItsCopy: release 1 writes a comment that mentions the
// issue's claimant while the base holds the publisher, and the listener loses the session before it
// takes the base's send of the mention. The base settles the mention failed and publishes the
// comment's ordinary copy to the claimant's subject once, while release 1 serves beside it and, on a
// second issue, once release 1 has stopped before the base decides the mention.
//
// If this test fails because it is brittle, delete it.
func TestAFailedMentionOfReleaseOneLeavesTheSessionItsCopy(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t, map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": "1s"})
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	beside := roll.makeIssue(t, base, "RFM")
	stopped, _ := base.createIssueIn(t, roll.project, "Release one RFM, release 1 stopped", "# Spec\n\nThe row's second issue.\n")
	for _, issue := range []string{beside, stopped} {
		when := "while release 1 serves"
		if issue == stopped {
			when = "once release 1 has stopped"
		}
		claimant := releaseOneSessionID()
		requireReleaseOneStatus(t, "the claimant's claim", releaseOneCall(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
			map[string]any{"actor": releaseOneSessionActor(claimant)}, agentBearer()), http.StatusOK)

		resume := roll.listener.failSends(func(sender, _ string) bool { return sender == releaseOneBaseSender })
		comment := releaseOneMention(t, head, issue, "A comment whose mention fails "+uuid.NewString()+".", "session:"+claimant)
		roll.listener.awaitArrival(t, releaseOneRelayWait, "the base's send of the mention "+when, func(a releaseOneArrival) bool {
			return a.sender == releaseOneBaseSender && strings.HasPrefix(a.key, comment)
		})
		if issue == stopped {
			stop(t, head)
		}
		roll.listener.setGone(claimant, true)
		resume()
		releaseOneEndBackOff(t, roll.database, comment)

		settled := awaitReleaseOneAttempt(t, roll.database, comment, 1, "the base to settle the mention "+when,
			func(a releaseOneAttempt) bool { return a.State != model.DeliveryStatePending })
		if settled.State != model.DeliveryStateFailed {
			t.Fatalf("%s the base settled the mention %+v, want failed", when, settled)
		}
		copies := testwait.Until(t, "the comment's ordinary copy to the claimant "+when, func() ([]releaseOneStreamCopy, bool) {
			copies := releaseOneOutboxCopies(t, roll, claimant, comment)
			return copies, len(copies) > 0
		})
		if len(copies) != 1 {
			t.Errorf("%s the claimant got %d ordinary copies of the comment, want one: %+v", when, len(copies), copies)
		}
		if sends := roll.listener.sendsOf(comment, ""); len(sends) > 0 {
			t.Errorf("%s the listener took a send of the failed mention: %+v", when, sends)
		}
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}
