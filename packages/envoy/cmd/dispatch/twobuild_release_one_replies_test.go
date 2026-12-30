//go:build twobuild_release_one

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAPersonsReplyOnTheBaseReachesItsThreadsAgentOnce: the base takes a reply below a comment that
// names nobody as one for nobody. Where the thread began with one agent, that agent gets the reply
// once all the same, as a mention in the thread's newest mode: below a New thread to the session that
// holds the issue, below one to a role, and below an old message whose agent wrote in the thread. The
// base holds the publisher, beside release 1 and then alone, after a rollback. A reply that names
// somebody itself, one below a post that was sent to nobody, an agent's own and one of release 1 with
// an empty list keep the mentions they were written with.
//
// Production change that fails it: no name_recipient_of_older_reply on events, and the replies reach
// nobody, or one that leaves the mention out of the event, and the two agents that the reply also
// reaches as an ordinary copy get it twice.
func TestAPersonsReplyOnTheBaseReachesItsThreadsAgentOnce(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head := roll.startHead(t)
	issue := roll.makeIssue(t, base, "RPR")
	threads := releaseOneAgentThreads(t, roll, base, head, issue)
	roll.markPhase(t, "the threads")
	beside := requireReleaseOneRepliesReachTheirAgents(t, roll, base, issue, releaseOneBaseSender, "beside release 1", threads)
	requireReleaseOneRepliesLeftAlone(t, roll, base, head, issue, threads[0])
	roll.markPhase(t, "the replies beside release 1")
	stop(t, head)
	alone := requireReleaseOneRepliesReachTheirAgents(t, roll, base, issue, releaseOneBaseSender, "after the rollback", threads)
	requireReleaseOneRepliesSentOnce(t, roll, append(beside, alone...))
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestReleaseOneSendsAPersonsReplyOfTheBaseOnce: the base stores the same replies while release 1
// holds the publisher, and release 1 sends each to its thread's agent once.
func TestReleaseOneSendsAPersonsReplyOfTheBaseOnce(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	head := roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1")
	base := roll.startBase(t)
	issue := roll.makeIssue(t, base, "RHR")
	threads := releaseOneAgentThreads(t, roll, base, head, issue)
	replies := requireReleaseOneRepliesReachTheirAgents(t, roll, base, issue, releaseOneHeadSender, "with release 1 publishing", threads)
	requireReleaseOneRepliesSentOnce(t, roll, replies)
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

type releaseOneAgentThread struct{ name, root, target, session, mode string }

func releaseOneAgentThreads(t *testing.T, roll *releaseOneRoll, base, head *dispatchProcess, issue string) []releaseOneAgentThread {
	t.Helper()
	claimant, holder, writer := releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID()
	role := "r-rpr-" + strings.ToLower(uniqueProjectKey(t, "R"))
	roll.listener.setRole(role, holder)
	requireReleaseOneStatus(t, "the claimant's claim", releaseOneCall(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
		map[string]any{"actor": releaseOneSessionActor(claimant)}, agentBearer()), http.StatusOK)
	newThread := func(target, mode string) string {
		return postReleaseOneComment(t, head, issue, map[string]any{
			"body": "Which key do the verifiers read?", "mentions": []map[string]string{{"target": target}}, "delivery": mode,
		}, asReleaseOnePerson())
	}
	threads := []releaseOneAgentThread{
		{"a New thread to the session that holds the issue", newThread("session:"+claimant, "aside"), "session:" + claimant, claimant, "aside"},
		{"a New thread to a role", newThread("role:"+role, "btw"), "role:" + role, holder, "btw"},
		{"an old message whose agent wrote in the thread", releaseOneIssueMessage(t, base, issue, "Which key does the writer read?", "session:"+writer, nil),
			"session:" + writer, writer, "steer"},
	}
	for _, thread := range threads {
		requireReleaseOneDeliveredOnce(t, roll, thread.root, thread.session, releaseOneRelayWait, thread.name)
	}
	requireReleaseOneStatus(t, "the agent's answer to the old message", releaseOneCall(t, base, http.MethodPost, "/api/v1/messages/"+threads[2].root+"/reply",
		releaseOneSessionAnswer(writer, "The old one.", 1), agentBearer()), http.StatusCreated)
	return threads
}

func postReleaseOneComment(t *testing.T, p *dispatchProcess, issue string, input map[string]any, header http.Header) string {
	t.Helper()
	return releaseOneID(t, "a comment on "+issue, releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/comments", input, header), http.StatusCreated)
}

func requireReleaseOneRepliesReachTheirAgents(
	t *testing.T, roll *releaseOneRoll, writer *dispatchProcess, issue, sender, when string, threads []releaseOneAgentThread,
) []string {
	t.Helper()
	replies := make([]string, len(threads))
	for index, thread := range threads {
		replies[index] = postReleaseOneComment(t, writer, issue, map[string]any{"body": "It is the new one, " + when + ".", "reply_to": thread.root}, asReleaseOnePerson())
	}
	for index, thread := range threads {
		reply, what := replies[index], "the base's reply "+when+" below "+thread.name
		send := requireReleaseOneDeliveredOnce(t, roll, reply, thread.session, releaseOneOnTime, what)
		if want := model.CommentMentionIdempotencyKey(reply, thread.target, thread.mode, 1); send.key != want || send.sender != sender {
			t.Errorf("%s was sent by %s under %s, want %s under %s", what, send.sender, send.key, sender, want)
		}
		frame, payload := decodeReleaseOneFrame(t, send)
		if attempt, mode := string(frame.Delivery["attempt"]), string(frame.Delivery["mode"]); attempt != "1" || mode != `"`+thread.mode+`"` {
			t.Errorf("the card of %s names attempt %s in mode %s, want attempt 1 in %s", what, attempt, mode, thread.mode)
		}
		var mentions []model.Mention
		if err := json.Unmarshal(payload["mentions"], &mentions); err != nil || len(mentions) != 1 || mentions[0].Target != thread.target || mentions[0].Delivery != thread.mode {
			t.Errorf("the event of %s mentions %s (%v), want %s in %s", what, payload["mentions"], err, thread.target, thread.mode)
		}
	}
	testwait.Until(t, "the events of the replies "+when+" to be published", func() (int, bool) {
		waiting := releaseOneCount(t, roll.database, "read the replies' events",
			`select count(*) from events where type = 'comment.created' and payload ->> 'id' = any($1) and published_at is null`, replies)
		return waiting, waiting == 0
	})
	for index, thread := range threads {
		if copies := releaseOneOutboxCopies(t, roll, thread.session, replies[index]); len(copies) != 0 {
			t.Errorf("the agent of %s got the reply %s as an ordinary copy too: %+v", thread.name, when, copies)
		}
	}
	return replies
}

func requireReleaseOneRepliesSentOnce(t *testing.T, roll *releaseOneRoll, replies []string) {
	t.Helper()
	releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the sweeps after the replies")
	for _, reply := range replies {
		if sends := roll.listener.sendsOf(reply, ""); len(sends) != 1 {
			t.Errorf("the reply %s was sent %d times, want once: %+v", reply, len(sends), sends)
		}
	}
	requireReleaseOneNoFailedAttempt(t, roll.database, "after the replies", replies...)
}

func requireReleaseOneRepliesLeftAlone(t *testing.T, roll *releaseOneRoll, base, head *dispatchProcess, issue string, thread releaseOneAgentThread) {
	t.Helper()
	other := "session:" + releaseOneSessionID()
	untold := postReleaseOneComment(t, base, issue, map[string]any{"body": "A post sent to nobody."}, asReleaseOnePerson())
	agent := agentBearer()
	for _, reply := range []struct {
		name   string
		writer *dispatchProcess
		input  map[string]any
		header http.Header
		want   []string
	}{
		{"the base's reply that names another session", base, map[string]any{"reply_to": thread.root, "mentions": []map[string]string{{"target": other}}}, asReleaseOnePerson(), []string{other}},
		{"the base's reply below a post that was sent to nobody", base, map[string]any{"reply_to": untold}, asReleaseOnePerson(), nil},
		{"an agent's reply on the base", base, map[string]any{"reply_to": thread.root, "actor": releaseOneSessionActor(releaseOneSessionID())}, agent, nil},
		{"release 1's reply with an empty list of mentions", head, map[string]any{"reply_to": thread.root, "mentions": []map[string]string{}}, asReleaseOnePerson(), nil},
	} {
		reply.input["body"] = fmt.Sprintf("This is %s.", reply.name)
		id := postReleaseOneComment(t, reply.writer, issue, reply.input, reply.header)
		mentions := releaseOneStrings(t, roll.database, "read whom "+reply.name+" mentions", `
			select target from comment_mentions where comment_id = $1::uuid
			union all select target from comment_deliveries where comment_id = $1::uuid and target not in (select target from comment_mentions where comment_id = $1::uuid)
			order by 1`, id)
		if !slices.Equal(mentions, reply.want) {
			t.Errorf("%s goes to %q, want %q", reply.name, mentions, reply.want)
		}
	}
}
