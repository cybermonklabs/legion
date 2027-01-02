//go:build twobuild_release_one

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAPersonsReplyOnTheBaseReachesItsThreadsAgentOnce: the base takes a reply below a comment as one
// for nobody but whom it names. Where the thread began with one agent, that agent gets the reply once
// all the same, as a mention: below a New thread of release 1, to a session or to a role, and below an
// old message, before the agent's first answer and after it. A reply that names nobody goes in the
// thread's newest mode. One that names another agent goes to both, in the mode its writer chose. The
// base holds the publisher, beside release 1.
//
// Production change that fails it: no name_recipient_of_older_reply on events, and an agent that has
// not answered yet gets nothing; one that acts only where the reply names nobody, and a reply that
// names another agent misses the thread's; or one that leaves a mention out of the event, and an agent
// that holds the issue or answered in the thread gets the reply a second time, as an ordinary copy.
func TestAPersonsReplyOnTheBaseReachesItsThreadsAgentOnce(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base, _, issue, threads := startReleaseOneReplies(t, roll, "RPR")
	replies := requireReleaseOneRepliesReachTheirAgents(t, roll, base, issue, releaseOneBaseSender, "beside release 1", threads)
	roll.markPhase(t, "the replies")
	requireReleaseOneRepliesSentOnce(t, roll, replies)
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestAPersonsReplyAfterARollbackReachesItsThreadsAgentOnce: the base alone, after a rollback, takes
// the same replies the same way below the threads that release 1 left.
//
// Production change that fails it: a recipient that a process of release 1 adds, and not the database.
func TestAPersonsReplyAfterARollbackReachesItsThreadsAgentOnce(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base, head, issue, threads := startReleaseOneReplies(t, roll, "RAR")
	stop(t, head)
	replies := requireReleaseOneRepliesReachTheirAgents(t, roll, base, issue, releaseOneBaseSender, "after the rollback", threads)
	roll.markPhase(t, "the replies")
	requireReleaseOneRepliesSentOnce(t, roll, replies)
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}

// TestAPersonsReplyGoesToTheSameAgentsOnTheBaseAndOnReleaseOne: a reply that names the thread's agent
// itself, one below a post that was sent to nobody, one below a comment that only names an agent, an
// agent's own and one of release 1 with an empty list keep the mentions they were written with.
//
// Production change that fails it: a trigger that acts below any comment with a mention, or on any
// writer's reply, and an agent that nobody wrote to gets the reply.
func TestAPersonsReplyGoesToTheSameAgentsOnTheBaseAndOnReleaseOne(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	base, head, issue, threads := startReleaseOneReplies(t, roll, "RGW")
	requireReleaseOneReplyRecipients(t, roll, base, head, issue, threads[0], threads[1])
}

func startReleaseOneReplies(t *testing.T, roll *releaseOneRoll, project string) (base, head *dispatchProcess, issue string, threads []releaseOneAgentThread) {
	t.Helper()
	base = roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	head = roll.startHead(t)
	issue = roll.makeIssue(t, base, project)
	threads = releaseOneAgentThreads(t, roll, base, head, issue)
	roll.markPhase(t, "the threads")
	return base, head, issue, threads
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
	claimant, holder := releaseOneSessionID(), releaseOneSessionID()
	role := "r-rpr-" + strings.ToLower(uniqueProjectKey(t, "R"))
	roll.listener.setRole(role, holder)
	requireReleaseOneStatus(t, "the claimant's claim", releaseOneCall(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
		map[string]any{"actor": releaseOneSessionActor(claimant)}, agentBearer()), http.StatusOK)
	newThread := func(name, target, session, mode string) releaseOneAgentThread {
		root := postReleaseOneComment(t, head, issue, map[string]any{
			"body": "Which key do the verifiers read?", "mentions": []map[string]string{{"target": target}}, "delivery": mode,
		}, asReleaseOnePerson())
		return releaseOneAgentThread{name, root, target, session, mode}
	}
	oldMessage := func(name string) releaseOneAgentThread {
		session := releaseOneSessionID()
		target := "session:" + session
		return releaseOneAgentThread{name, releaseOneIssueMessage(t, base, issue, "Which key does the writer read?", target, nil), target, session, "steer"}
	}
	answerer := releaseOneSessionID()
	threads := []releaseOneAgentThread{
		newThread("a New thread to the session that holds the issue", "session:"+claimant, claimant, "aside"),
		newThread("a New thread to a role", "role:"+role, holder, "btw"),
		oldMessage("an old message"),
		newThread("a New thread whose agent answered", "session:"+answerer, answerer, "aside"),
		oldMessage("an old message whose agent answered"),
	}
	for _, thread := range threads {
		requireReleaseOneDeliveredOnce(t, roll, thread.root, thread.session, releaseOneRelayWait, thread.name)
	}
	for path, thread := range map[string]releaseOneAgentThread{"/api/v1/comments/": threads[3], "/api/v1/messages/": threads[4]} {
		requireReleaseOneStatus(t, "the agent's answer in "+thread.name, releaseOneCall(t, base, http.MethodPost, path+thread.root+"/reply",
			releaseOneSessionAnswer(thread.session, "The old one.", 1), agentBearer()), http.StatusCreated)
	}
	return threads
}

func postReleaseOneComment(t *testing.T, p *dispatchProcess, issue string, input map[string]any, header http.Header) string {
	t.Helper()
	return releaseOneID(t, "a comment on "+issue, releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/comments", input, header), http.StatusCreated)
}

type releaseOneThreadReply struct {
	id, what, mode string
	agents         map[string]string
}

// requireReleaseOneRepliesReachTheirAgents posts two replies of a person below each thread, one that
// names nobody and one that names another agent in the next mode, which is the thread's newest mode
// from then on. Each agent gets its one card and no ordinary copy.
func requireReleaseOneRepliesReachTheirAgents(
	t *testing.T, roll *releaseOneRoll, writer *dispatchProcess, issue, sender, when string, threads []releaseOneAgentThread,
) []releaseOneThreadReply {
	t.Helper()
	next := map[string]string{"steer": "aside", "aside": "btw", "btw": "steer"}
	var replies []releaseOneThreadReply
	for index, thread := range threads {
		id := postReleaseOneComment(t, writer, issue, map[string]any{"body": "It is the new one, " + when + ".", "reply_to": thread.root}, asReleaseOnePerson())
		replies = append(replies, releaseOneThreadReply{id, "the base's reply " + when + " below " + thread.name, thread.mode, map[string]string{thread.target: thread.session}})
		other, mode := releaseOneSessionID(), next[thread.mode]
		id = postReleaseOneComment(t, writer, issue, map[string]any{
			"body": "[@Osprey](dispatch://agent/" + other + ") can check it, " + when + ".", "reply_to": thread.root, "delivery": mode,
		}, asReleaseOnePerson())
		replies = append(replies, releaseOneThreadReply{id, "the base's reply " + when + " that names another agent below " + thread.name, mode,
			map[string]string{thread.target: thread.session, "session:" + other: other}})
		threads[index].mode = mode
	}
	ids := make([]string, len(replies))
	for index, reply := range replies {
		ids[index] = reply.id
		named := slices.Sorted(maps.Keys(reply.agents))
		for _, target := range named {
			what := reply.what + ", to " + target
			send := requireReleaseOneDeliveredOnce(t, roll, reply.id, reply.agents[target], releaseOneOnTime, what)
			if want := model.CommentMentionIdempotencyKey(reply.id, target, reply.mode, 1); send.key != want || send.sender != sender {
				t.Errorf("%s was sent by %s under %s, want %s under %s", what, send.sender, send.key, sender, want)
			}
			frame, payload := decodeReleaseOneFrame(t, send)
			if attempt, mode := string(frame.Delivery["attempt"]), string(frame.Delivery["mode"]); attempt != "1" || mode != `"`+reply.mode+`"` {
				t.Errorf("the card of %s names attempt %s in mode %s, want attempt 1 in %s", what, attempt, mode, reply.mode)
			}
			var mentions []model.Mention
			if err := json.Unmarshal(payload["mentions"], &mentions); err != nil {
				t.Errorf("the event of %s mentions %s: %v", what, payload["mentions"], err)
			}
			var targets []string
			for _, mention := range mentions {
				targets = append(targets, mention.Target)
				if mention.Delivery != reply.mode {
					t.Errorf("the event of %s mentions %s in %s, want %s", what, mention.Target, mention.Delivery, reply.mode)
				}
			}
			slices.Sort(targets)
			if !slices.Equal(targets, named) {
				t.Errorf("the event of %s mentions %q, want %q", what, targets, named)
			}
		}
	}
	testwait.Until(t, "the events of the replies "+when+" to be published", func() (int, bool) {
		waiting := releaseOneCount(t, roll.database, "read the replies' events",
			`select count(*) from event_delivery where type = 'comment.created' and payload ->> 'id' = any($1) and published_at is null`, ids)
		return waiting, waiting == 0
	})
	stream := releaseOneStreamCopies(t, roll.js)
	sends := roll.listener.sends()
	for _, reply := range replies {
		for target, session := range reply.agents {
			if !slices.ContainsFunc(stream, func(copied releaseOneStreamCopy) bool { return copied.brings(session, reply.id) }) {
				t.Errorf("the read of the stream lacks the card of %s to %s, so it proves nothing of an ordinary copy", reply.what, target)
			}
			if copies := releaseOneCopiesNotSent(stream, sends, session, reply.id); len(copies) != 0 {
				t.Errorf("%s reached %s as an ordinary copy too: %+v", reply.what, target, copies)
			}
		}
	}
	return replies
}

func requireReleaseOneRepliesSentOnce(t *testing.T, roll *releaseOneRoll, replies []releaseOneThreadReply) {
	t.Helper()
	releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the sweeps after the replies")
	for _, reply := range replies {
		if sends := roll.listener.sendsOf(reply.id, ""); len(sends) != len(reply.agents) {
			t.Errorf("%s was sent %d times, want once to each of its %d agents: %+v", reply.what, len(sends), len(reply.agents), sends)
		}
		requireReleaseOneNoFailedAttempt(t, roll.database, "after the replies", reply.id)
	}
}

// requireReleaseOneReplyRecipients reads whom a reply goes to, in the thread's own mode, where the
// trigger has nothing to add and where release 1's own server decides the same: an agent counts as
// named only by the target of the thread's first post, so a reply that names the holder of a thread's
// role goes to the role too.
func requireReleaseOneReplyRecipients(
	t *testing.T, roll *releaseOneRoll, base, head *dispatchProcess, issue string, thread, roleThread releaseOneAgentThread,
) {
	t.Helper()
	other := "session:" + releaseOneSessionID()
	untold := postReleaseOneComment(t, base, issue, map[string]any{"body": "A post sent to nobody."}, asReleaseOnePerson())
	naming := func(writer *dispatchProcess) string {
		named := releaseOneSessionID()
		root := postReleaseOneComment(t, writer, issue, map[string]any{
			"body": "The agent of dispatch://session/" + named + " wrote the key.", "mentions": []map[string]string{{"target": "session:" + named}},
		}, asReleaseOnePerson())
		requireReleaseOneDeliveredOnce(t, roll, root, named, releaseOneRelayWait, "a comment that names an agent")
		return root
	}
	onlyNamed := map[string]string{"the base's comment": naming(base), "a comment of release 1": naming(head)}
	both := func(targets ...string) []string { slices.Sort(targets); return targets }
	list := func(target string) []map[string]string { return []map[string]string{{"target": target}} }
	agent := agentBearer()
	type row struct {
		name   string
		writer *dispatchProcess
		input  map[string]any
		header http.Header
		want   []string
	}
	rows := []row{
		{"the base's reply whose list of mentions leaves the thread's agent out", base,
			map[string]any{"reply_to": thread.root, "mentions": list(other), "delivery": thread.mode}, asReleaseOnePerson(), both(other, thread.target)},
		{"the base's reply below a post that was sent to nobody", base, map[string]any{"reply_to": untold}, asReleaseOnePerson(), nil},
		{"an agent's reply on the base", base,
			map[string]any{"reply_to": thread.root, "actor": releaseOneSessionActor(releaseOneSessionID())}, agent, nil},
		{"release 1's reply with an empty list of mentions", head,
			map[string]any{"reply_to": thread.root, "mentions": []map[string]string{}}, asReleaseOnePerson(), nil},
	}
	for name, root := range onlyNamed {
		rows = append(rows,
			row{"the base's reply below " + name + " that only names an agent", base, map[string]any{"reply_to": root}, asReleaseOnePerson(), nil},
			row{"the base's reply that names another agent below " + name + " that only names one", base,
				map[string]any{"reply_to": root, "mentions": list(other)}, asReleaseOnePerson(), []string{other}})
	}
	for name, writer := range map[string]*dispatchProcess{"the base's": base, "release 1's": head} {
		rows = append(rows,
			row{name + " reply that names the thread's agent", writer,
				map[string]any{"reply_to": thread.root, "text": "[@Marlin](dispatch://agent/" + thread.session + ")", "delivery": thread.mode},
				asReleaseOnePerson(), []string{thread.target}},
			row{name + " reply that names the thread's role", writer,
				map[string]any{"reply_to": roleThread.root, "text": "dispatch://role/" + strings.TrimPrefix(roleThread.target, "role:"), "delivery": roleThread.mode},
				asReleaseOnePerson(), []string{roleThread.target}},
			row{name + " reply that names the holder of the thread's role", writer,
				map[string]any{"reply_to": roleThread.root, "text": "[@Marlin](dispatch://agent/" + roleThread.session + ")", "delivery": roleThread.mode}, asReleaseOnePerson(),
				both(roleThread.target, "session:"+roleThread.session)})
	}
	for _, reply := range rows {
		body := fmt.Sprintf("This is %s.", reply.name)
		if text, ok := reply.input["text"].(string); ok {
			body += " " + text
			delete(reply.input, "text")
		}
		reply.input["body"] = body
		id := postReleaseOneComment(t, reply.writer, issue, reply.input, reply.header)
		mentions := releaseOneStrings(t, roll.database, "read whom "+reply.name+" mentions", `
			select target from comment_mentions where comment_id = $1::uuid
			union all select target from comment_deliveries where comment_id = $1::uuid and target not in (select target from comment_mentions where comment_id = $1::uuid)
			order by 1`, id)
		if !slices.Equal(mentions, reply.want) {
			t.Errorf("%s goes to %q, want %q", reply.name, mentions, reply.want)
		}
		sent := releaseOneStrings(t, roll.database, "read the attempts of "+reply.name, `select target from comment_deliveries where comment_id = $1::uuid order by 1`, id)
		if !slices.Equal(sent, reply.want) {
			t.Errorf("%s has attempts to %q, want one to each of %q", reply.name, sent, reply.want)
		}
	}
}
