//go:build twobuild

package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestFormCopiesBesideTheClaimantsCopy(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC03/the listener's answer is lost", run: func(c *copiesCase) { btwLostBesideTheCopy(c, sendLost) }},
		{name: "FC03/btw times out on its receipt", run: func(c *copiesCase) { btwLostBesideTheCopy(c, sendTimesOut) }},
		{name: "FC03/the topic's frame after btw", run: func(c *copiesCase) {
			s, text := c.claimant("S", c.topic()), c.newText()
			topic := c.copiesRig.holdCopies(c.t, c.topicSubject("comment.created"), text)
			btw := c.sending(s.target(), "btw", 1, sendLost)
			post := c.commentWith(map[string]any{"body": text}, "btw", s.target())
			created := topic.keep()
			c.tried(btw, post)
			topic.land(created)
			c.expire(post, s.target(), 1, "btw")
			c.idle()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expectOn("S follows the topic, whose frame comes after btw",
				[]string{"btw@S#1", "topic created", "copy created [btw@S#1]", "steer@S#2 retry"},
				[]string{"btw@S#1", "steer@S#2 retry"})
		}},
		{name: "FC03/the topic's frame first", run: func(c *copiesCase) {
			s := c.claimant("S", c.topic())
			btw := c.sending(s.target(), "btw", 1, sendHeld)
			post := c.comment("btw", s.target())
			c.awaitStored(c.topicSubject("comment.created"), post)
			c.tried(btw, post)
			btw.landHeld(c.t)
			c.expire(post, s.target(), 1, "btw")
			c.idle()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expectOn("S follows the topic, whose frame comes first",
				[]string{"topic created", "btw@S#1", "copy created [btw@S#1]", "steer@S#2 retry"},
				[]string{"topic created", "steer@S#2 retry"})
		}},
		{name: "FC06/as written", run: func(c *copiesCase) {
			s := c.claimant("S")
			post := refusedBesideTheCopy(c, s, "btw", c.newText())
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("the card, then the Retry", "copy created []", "steer@S#2 retry")
		}},
		{name: "FC06/the edit's card has reached S", run: func(c *copiesCase) {
			s := c.claimant("S")
			post := refusedBesideTheCopy(c, s, "btw", c.newText())
			c.edit(post)
			c.idle()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("both cards, then the Retry of the new text", "copy created []", "copy edited", "steer@S#2 retry v1")
		}},
		{name: "FC06/the edit's card is held", run: func(c *copiesCase) {
			s := c.claimant("S")
			post := refusedBesideTheCopy(c, s, "btw", c.newText())
			land := editWithItsCardHeld(c, s, post)
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			land()
			s.expect("the Retry of the new text before its card", "copy created []", "steer@S#2 retry v1", "copy edited")
		}},
		{name: "FC07/no try has an answer", run: func(c *copiesCase) {
			s := c.claimant("S")
			copyThenBtwThenRetry(c, s, nil, func(btw *sendRule, post string) { c.endsUnanswered(btw, post, 1) })
		}},
		{name: "FC07/a last try is refused", run: func(c *copiesCase) {
			s := c.claimant("S")
			copyThenBtwThenRetry(c, s, nil, func(btw *sendRule, post string) {
				c.tried(btw, post)
				btw.becomes(sendRefused)
				c.due(post)
				c.attemptReads(post, s.target(), 1, "failed btw")
				c.idle()
			})
		}},
		{name: "FC07/S follows the topic", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.claimant("S", c.topic())
			btw := c.sending(s.target(), "btw", 1, sendHeld)
			post := c.comment("btw", s.target())
			c.endsUnanswered(btw, post, 1)
			btw.landHeld(c.t)
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("the topic's frame, its copy, btw and the Retry",
				"topic created", "copy created [btw@S#1]", "btw@S#1", "steer@S#2 retry")
		}},
		{name: "FC07/the listener closes the connection once it stored btw", run: func(c *copiesCase) {
			s := c.claimant("S")
			btw := c.sending(s.target(), "btw", 1, sendCutOff, sendRefused)
			post := c.comment("btw", s.target())
			btw.awaitTries(c.t, 2)
			c.attemptReads(post, s.target(), 1, "failed btw")
			c.idle()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expectOn("the copy names the send whose answer the closed connection lost",
				[]string{"btw@S#1", "copy created [btw@S#1]", "steer@S#2 retry"},
				[]string{"btw@S#1", "steer@S#2 retry"})
		}},
		{name: "FC08b", run: func(c *copiesCase) {
			s, text := c.claimant("S"), c.newText()
			release := c.holdCopiesTo(s, text).refuseEach()
			btw, steer := c.sending(s.target(), "btw", 1, sendHeld), c.sending(s.target(), "steer", 2, sendHeld)
			post := c.commentWith(map[string]any{"body": text}, "btw", s.target())
			c.tried(btw, post)
			c.expire(post, s.target(), 1, "btw")
			c.retry(post, s.target(), "steer")
			c.tried(steer, post)
			c.expire(post, s.target(), 2, "steer")
			release()
			c.idle()
			btw.landHeld(c.t)
			steer.landHeld(c.t)
			s.expectOn("the copy names both sends",
				[]string{"copy created [btw@S#1, steer@S#2 retry]", "btw@S#1", "steer@S#2 retry"},
				[]string{"copy created [btw@S#1, steer@S#2 retry]", "steer@S#2 retry"})
		}},
		{name: "FC12", run: func(c *copiesCase) {
			s, u := c.claimant("S"), c.session("U")
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "sent btw")
			c.edit(post, u.target())
			c.attemptReads(post, u.target(), 1, "sent steer")
			s.expect("btw, then the edit's copy", "btw@S#1", "copy edited [steer@U#1]")
			u.expect("U is shown the comment", "steer@U#1 v1")
			c.retry(post, u.target(), "steer")
			c.attemptReads(post, u.target(), 2, "sent steer duplicate")
			u.expect("U is shown the comment once")
			edited := "dispatch-" + readCopiesRow[string](c.t, c.copiesRig, "the edit's event",
				`select max(id)::text from events where type = 'comment.edited' and payload ->> 'id' = $1`, post)
			sends := c.front.sentOf(post)
			if last := sends[len(sends)-1]; c.markedSend(last.delivery) != "steer@U#2 retry v1" || last.delivery.EventKey != edited {
				c.t.Errorf("U's Retry goes out as %s, want a retry_key of the edit's event %s", jsonBody(c.t, last.delivery), edited)
			}
		}},
		{name: "FC14/S claims the issue", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.claimant("S")
			s.stop()
			btw := c.sending(s.target(), "btw", 1, sendLost)
			post := c.comment("btw", s.target())
			c.endsUnanswered(btw, post, 1)
			s.startsAgain()
			s.expect("a late btw and its copy", "btw@S#1", "copy created [btw@S#1]")
		}},
		{name: "FC14/nobody claims the issue", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.session("S")
			btw := c.sending(s.target(), "btw", 1, sendHeld)
			post := c.comment("btw", s.target())
			c.endsUnanswered(btw, post, 1)
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("the Retry", "steer@S#2 retry")
			s.stop()
			btw.landHeld(c.t)
			s.startsAgain()
			s.expect("a btw that lands late", "btw@S#1")
		}},
		{name: "FC21", run: func(c *copiesCase) {
			parent := c.comment("")
			s := c.claimant("S")
			copyThenBtwThenRetry(c, s, map[string]any{"reply_to": parent}, func(btw *sendRule, post string) { c.endsUnanswered(btw, post, 1) })
		}},
		{name: "FC26b/as written", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.claimant("S")
			post := goneBesideTheCopy(c, s)
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("the copy, then the Retry in the mode it names", "copy created [steer@S#1]", "steer@S#2 retry")
		}},
		{name: "FC26b/the edit's card is held", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.claimant("S")
			post := goneBesideTheCopy(c, s)
			land := editWithItsCardHeld(c, s, post)
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			land()
			s.expect("the copy, then the Retry of the new text", "copy created [steer@S#1]", "steer@S#2 retry v1", "copy edited")
		}},
		{name: "FC26b/a Retry in aside", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.claimant("S")
			post := goneBesideTheCopy(c, s)
			c.retry(post, s.target(), "aside")
			c.attemptReads(post, s.target(), 2, "sent aside")
			s.expect("the copy, then the Retry in another mode", "copy created [steer@S#1]", "aside@S#2 retry")
		}},
		{name: "FC32b", run: func(c *copiesCase) {
			s := c.claimant("S")
			post := refusedBesideTheCopy(c, s, "steer", c.newText())
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("the card, then the Retry in the first mode", "copy created []", "steer@S#2 retry")
		}},
	})
}

func btwLostBesideTheCopy(c *copiesCase, lost sendAct) {
	c.t.Helper()
	s := c.claimant("S")
	btw := c.sending(s.target(), "btw", 1, lost)
	post := c.comment("btw", s.target())
	c.endsUnanswered(btw, post, 1)
	c.retry(post, s.target(), "steer")
	c.attemptReads(post, s.target(), 2, "sent steer")
	s.expectOn("btw, its copy and the Retry",
		[]string{"btw@S#1", "copy created [btw@S#1]", "steer@S#2 retry"},
		[]string{"btw@S#1", "steer@S#2 retry"})
}

func refusedBesideTheCopy(c *copiesCase, s *copiesSession, mode, text string) string {
	c.t.Helper()
	c.sending(s.target(), mode, 1, sendRefused)
	post := c.commentWith(map[string]any{"body": text}, mode, s.target())
	c.attemptReads(post, s.target(), 1, "failed "+mode)
	c.idle()
	return post
}

func goneBesideTheCopy(c *copiesCase, s *copiesSession) string {
	c.t.Helper()
	steer := c.sending(s.target(), "steer", 1, sendGone)
	post := c.comment("steer", s.target())
	c.endsUnanswered(steer, post, 1)
	return post
}

func editWithItsCardHeld(c *copiesCase, s *copiesSession, post string) (land func()) {
	c.t.Helper()
	text := c.newText()
	cards := c.holdCopiesTo(s, text)
	c.editTo(post, text)
	card := cards.keep()
	c.idle()
	return func() { cards.land(card) }
}

func copyThenBtwThenRetry(c *copiesCase, s *copiesSession, input map[string]any, fail func(btw *sendRule, post string)) {
	c.t.Helper()
	btw := c.sending(s.target(), "btw", 1, sendHeld)
	body := map[string]any{"body": c.newText()}
	for name, value := range input {
		body[name] = value
	}
	post := c.commentWith(body, "btw", s.target())
	fail(btw, post)
	btw.landHeld(c.t)
	c.retry(post, s.target(), "steer")
	c.attemptReads(post, s.target(), 2, "sent steer")
	s.expectOn("the copy, then btw, then the Retry",
		[]string{"copy created [btw@S#1]", "btw@S#1", "steer@S#2 retry"},
		[]string{"copy created [btw@S#1]", "steer@S#2 retry"})
}

func TestFormCopiesOfAnAnswerWhileBtwHasNoSession(t *testing.T) {
	heldBtw := func(c *copiesCase) (s *copiesSession, post string) {
		c.t.Helper()
		role := c.routeRole("R")
		h := c.session("H")
		h.takes(role)
		c.routes(role)
		h.stop()
		s = c.session("S")
		btw := c.sending(s.target(), "btw", 1, sendUnavailable)
		post = c.comment("btw", s.target())
		c.awaitStored(contracts.LegacyAgentSubject(h.id), post)
		c.tried(btw, post)
		c.putOff(post, 1)
		c.exec(c.t, "leave btw with no session", `
			with put_off as (update events set next_attempt_at = now() + interval '1 hour' where published_at is null and payload ->> 'id' = $1::text),
			intents as (update delivery_intents set next_attempt_at = now() + interval '1 hour' where post_id = $1::uuid)
			update comment_deliveries set session_id = null where comment_id = $1::uuid
		`, post)
		c.leftPending, c.leftEvents = 1, 1
		s.takes(role)
		s.expect("H's copy names btw", "copy created [btw@S#1]")
		return s, post
	}
	answered := func(c *copiesCase, by *copiesSession, post, target string, status int) {
		c.t.Helper()
		if answer := c.answers(by, post, target, 1, map[string]any{"body": "I read it."}); answer.status != status {
			c.t.Fatalf("%s's answer to btw: %s, want %d", by.label, answer, status)
		}
	}
	runCopiesRows(t, []copiesRow{
		{name: "FC14b/S answers", hosts: onTheRecorder, run: func(c *copiesCase) {
			s, post := heldBtw(c)
			answered(c, c.session("X"), post, s.target(), http.StatusForbidden)
			answered(c, s, post, s.target(), http.StatusCreated)
			c.attemptReads(post, s.target(), 1, "sent btw answered")
		}},
		{name: "FC14b/the session that replaced S answers", hosts: onTheRecorder, run: func(c *copiesCase) {
			s, post := heldBtw(c)
			s.stop()
			s2 := c.session("S2")
			s2.takesFrom(c.issueRole("Z"), s)
			answered(c, c.session("X"), post, s.target(), http.StatusForbidden)
			answered(c, s2, post, s.target(), http.StatusCreated)
			c.attemptReads(post, s.target(), 1, "sent btw answered")
		}},
		{name: "FC14b/btw is past its bound", hosts: onTheRecorder, run: func(c *copiesCase) {
			s, post := heldBtw(c)
			c.expire(post, s.target(), 1, "btw")
			answered(c, c.session("X"), post, s.target(), http.StatusForbidden)
			answered(c, s, post, s.target(), http.StatusCreated)
			c.attemptReads(post, s.target(), 1, "sent btw answered")
		}},
	})
}
