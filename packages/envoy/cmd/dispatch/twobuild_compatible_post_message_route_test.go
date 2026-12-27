//go:build twobuild

package main

import (
	"net/http"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestFormCopiesOfARetryThroughTheMessageRoute(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "MR1/a Retry, an error and a second Retry", before: writesMessage, run: func(c *copiesCase) {
			s := c.session("S")
			reply := c.failedRelease1Reply("btw", s.target())
			c.messageRetry(reply, "steer")
			c.attemptReads(reply, s.target(), 2, "sent steer")
			s.expect("the Retry", "steer@S#2 retry")
			c.requireErrorOf(s, reply, 2)
			c.messageRetry(reply, "steer")
			c.attemptReads(reply, s.target(), 3, "sent steer")
			s.expect("the second Retry", "steer@S#3 retry n3")
		}},
		{name: "MR1/two numbers", before: writesMessage, run: func(c *copiesCase) {
			s, u := c.session("S"), c.session("T")
			reply := c.failedRelease1Reply("btw", u.target(), s.target())
			c.unmentions(reply, u.target())
			if number := c.messageRetry(reply, "steer"); number != 3 {
				c.t.Errorf("the Retry has the number %d on the message, want 3", number)
			}
			c.attemptReads(reply, s.target(), 2, "sent steer")
			c.requireSharedIDs(s, reply, 2, model.MessageIdempotencyKey(reply, "steer"))
			s.expect("the Retry under the comment's number", "steer@S#2 retry")
		}},
		{name: "MR1/a Retry takes a lapsed attempt in its own mode", before: writesMessage, run: func(c *copiesCase) {
			s := c.session("S", c.topic())
			reply := c.failedRelease1Reply("steer", s.target())
			s.expect("the topic's frame of the reply", "topic created")
			retriedAndLapsed(c, s, reply)
			c.exec(c.t, "leave an attempt that no person's Retry opened", `
				update comment_deliveries set person_retry = null where comment_id = $1 and attempt = 2
			`, reply)
			c.takesTheLapsedAttempt(s, reply, "steer")
			if marked := readCopiesRow[bool](c.t, c.copiesRig, "whether a person's Retry opened an attempt", `
				select coalesce(person_retry, false) from comment_deliveries where comment_id = $1 and attempt = 2
			`, reply); !marked {
				c.t.Error("the resumed attempt is not marked as a person's Retry")
			}
			s.expect("the Retry after the topic's frame", "steer@S#2 retry")
		}},
		{name: "MR1/a Retry in another mode takes a lapsed attempt after an edit", before: writesMessage, run: func(c *copiesCase) {
			s := c.session("S")
			reply := c.failedRelease1Reply("steer", s.target())
			retriedAndLapsed(c, s, reply)
			c.exec(c.t, "leave an attempt with no known session", `
				update comment_deliveries set session_id = null where comment_id = $1 and attempt = 2
			`, reply)
			c.edit(reply)
			c.takesTheLapsedAttempt(s, reply, "aside")
			s.expect("the Retry in its own mode, with the new text", "aside@S#2 retry v1")
		}},
		{name: "MR1/a post of release 1's message route whose first attempt names its author", hosts: onTheOlderHost, before: writesMessage, run: func(c *copiesCase) {
			s := c.session("S", c.topic())
			post := writtenByRelease1(c, s, c.newText())
			c.attemptReads(post, s.target(), 1, "sent steer")
			s.expectOnce("the post", "topic created", "steer@S#1")
		}},
		{name: "MR1/a Retry that another session asks for", hosts: onTheOlderHost, before: writesMessage, run: func(c *copiesCase) {
			s, asker := c.session("S", c.topic()), c.session("X")
			reply := c.failedRelease1Reply("steer", s.target())
			s.expect("the topic's frame of the reply", "topic created")
			answer := c.asSession(asker.id, http.MethodPost, "/api/v1/messages/"+reply+"/deliveries", map[string]any{"delivery": "steer"})
			if answer.status != http.StatusCreated {
				c.t.Fatalf("the session's Retry: %s, want 201", answer)
			}
			c.attemptReads(reply, s.target(), 2, "sent steer")
			s.expect("the session's Retry", "steer@S#2 retry")
		}},
		{name: "MR1/the reply no longer mentions S", before: writesMessage, run: func(c *copiesCase) {
			s, u := c.session("S"), c.session("T")
			reply := c.failedRelease1Reply("btw", s.target())
			c.putOff(reply, 2)
			c.messageRetry(reply, "steer")
			c.unmentions(reply, s.target())
			c.release1Edit(reply, u.target())
			c.attemptReads(reply, u.target(), 1, "sent steer")
			c.due(reply)
			c.attemptReads(reply, s.target(), 2, "failed steer")
			s.expect("a mention that is gone")
			u.expect("T's own mention", "steer@T#1 v1")
		}},
	})
}

func retriedAndLapsed(c *copiesCase, s *copiesSession, reply string) {
	c.t.Helper()
	first := c.sending(s.target(), "steer", 2, sendUnavailable)
	c.messageRetry(reply, "steer")
	c.tried(first, reply)
	c.lapse(reply, s.target(), 2)
	c.front.drop(first)
}

func (c *copiesCase) takesTheLapsedAttempt(s *copiesSession, reply, mode string) {
	c.t.Helper()
	if number := c.messageRetry(reply, mode); number != 2 {
		c.t.Errorf("the Retry has the number %d, want the lapsed attempt's own, 2", number)
	}
	c.due(reply)
	c.attemptReads(reply, s.target(), 2, "sent "+mode)
}

func (c *copiesCase) requireSharedIDs(s *copiesSession, post string, attempt int, key string) {
	c.t.Helper()
	members := c.storedMembers(post, s.target(), attempt)
	sends := c.front.sentOf(post)
	if at := slices.IndexFunc(sends, func(send frontSend) bool { return send.attempt == attempt }); at < 0 {
		c.t.Errorf("Dispatch sent %d frames of the post and none with the comment's number %d", len(sends), attempt)
	} else if got, want := jsonBody(c.t, sends[at].delivery), jsonBody(c.t, members); got != want {
		c.t.Errorf("Dispatch sent the delivery part %s, want the shared function's %s", got, want)
	}
	subject := contracts.LegacyAgentSubject(s.id)
	stored, err := c.js.GetLastMsg(bus.Stream, subject)
	if err != nil {
		c.t.Fatalf("read the Retry's stored frame: %v", err)
	}
	var item contracts.Envelope
	c.decode("the Retry's stored frame", stored.Data, &item)
	if want := contracts.AgentSendDedupeKey(s.id, key); item.DedupeKey != want {
		c.t.Errorf("the Retry's frame has the key %q, want %q", item.DedupeKey, want)
	}
	sent, err := bus.CommentSendMsgID(item.DedupeKey, members)
	if err != nil {
		c.t.Fatalf("make the stream's id of the Retry: %v", err)
	}
	if got := stored.Header.Get(natsgo.MsgIdHdr); got != bus.ForwardMsgID(sent, subject) {
		c.t.Errorf("the stream holds the Retry under %q, want the shared function's %q", got, bus.ForwardMsgID(sent, subject))
	}
}
