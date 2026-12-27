//go:build twobuild

package main

import (
	"net/http"
	"testing"
)

func TestFormCopiesOfARetryInOneMode(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC32/after an error", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.session("S")
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "sent btw")
			s.expect("btw", "btw@S#1")
			if answer := c.answers(s, post, s.target(), 1, map[string]any{"error": "I cannot say."}); answer.status != http.StatusOK {
				c.t.Fatalf("S's error: %s, want 200", answer)
			}
			c.retry(post, s.target(), "btw")
			c.attemptReads(post, s.target(), 2, "sent btw")
			s.expect("the question runs again", "btw@S#2 retry n2")
			if answer := c.answers(s, post, s.target(), 2, map[string]any{"body": "I read it."}); answer.status != http.StatusCreated {
				c.t.Fatalf("S's answer: %s, want 201", answer)
			}
			c.retry(post, s.target(), "btw")
			c.attemptReads(post, s.target(), 3, "sent btw duplicate")
			s.expect("a third press once the second is answered")
		}},
		{name: "FC32/after an edit", run: func(c *copiesCase) { retryOfAnEditedBtw(c, false) }},
		{name: "FC32/an edit after the press and before its first try", run: func(c *copiesCase) { retryOfAnEditedBtw(c, true) }},
		{name: "FC32/two Retries, each after an edit", run: func(c *copiesCase) { twoRetriesOfALapsedSteer(c, false) }},
		{name: "FC32/two Retries, an edit after the second press", run: func(c *copiesCase) { twoRetriesOfALapsedSteer(c, true) }},
		{name: "FC32/a later try is a duplicate", run: func(c *copiesCase) {
			s, post := editedBetweenTries(c, sendLost, sendTaken, "sent steer duplicate")
			retryShowsTheNewText(c, s, post)
		}},
		{name: "FC32/the first try never reaches the stream", run: func(c *copiesCase) {
			s, post := editedBetweenTries(c, sendGone, sendTaken, "sent steer")
			retryShowsTheNewText(c, s, post)
		}},
		{name: "FC32/the later try's answer is lost too", run: func(c *copiesCase) {
			s, post := editedBetweenTries(c, sendGone, sendLostIfNew, "sent steer duplicate")
			retryShowsTheNewText(c, s, post)
		}},
		{name: "FC32/a Retry whose answer is lost is tried again after an edit", run: func(c *copiesCase) {
			s := c.session("S")
			first := c.sending(s.target(), "steer", 1, sendGone)
			post := c.comment("steer", s.target())
			c.endsUnanswered(first, post, 1)
			again := c.sending(s.target(), "steer", 2, sendLost, sendUnavailable)
			c.retry(post, s.target(), "steer")
			c.tried(again, post)
			c.edit(post)
			again.becomes(sendTaken)
			c.due(post)
			c.attemptReads(post, s.target(), 2, "sent steer duplicate")
			s.expect("the Retry's first text once", "steer@S#2 retry")
		}},
	})
}

func retryOfAnEditedBtw(c *copiesCase, afterThePress bool) {
	c.t.Helper()
	s := c.claimant("S")
	post := c.comment("btw", s.target())
	c.attemptReads(post, s.target(), 1, "sent btw")
	c.idle()
	var land func()
	if afterThePress {
		c.putOff(post, 2)
		c.retry(post, s.target(), "btw")
		c.leftPending = 1
		land = editWithItsCardHeld(c, s, post)
		c.leftPending = 0
		c.due(post)
	} else {
		land = editWithItsCardHeld(c, s, post)
		c.retry(post, s.target(), "btw")
	}
	c.attemptReads(post, s.target(), 2, "sent btw")
	land()
	s.expect("the question runs with the new text", "btw@S#1", "btw@S#2 retry n2 v1", "copy edited")
}

func twoRetriesOfALapsedSteer(c *copiesCase, afterThePress bool) {
	c.t.Helper()
	s := c.session("S")
	steer := c.sending(s.target(), "steer", 1, sendLostIfNew, sendUnavailable)
	post := c.comment("steer", s.target())
	c.tried(steer, post)
	c.lapse(post, s.target(), 1)
	c.edit(post)
	steer.becomes(sendLostIfNew, sendLostIfNew, sendUnavailable)
	c.retry(post, s.target(), "steer")
	c.due(post)
	s.sees("steer@S#1")
	s.sees("steer@S#1 retry n1 v1")
	c.tried(steer, post)
	c.lapse(post, s.target(), 1)
	if afterThePress {
		c.putOff(post, 1)
		c.retry(post, s.target(), "steer")
		c.edit(post)
	} else {
		c.edit(post)
		c.retry(post, s.target(), "steer")
	}
	steer.becomes(sendLostIfNew)
	c.due(post)
	c.attemptReads(post, s.target(), 1, "sent steer duplicate")
	s.expect("the newest text once", "steer@S#1 retry n1 v2")
}

func editedBetweenTries(c *copiesCase, first, later sendAct, reads string) (s *copiesSession, post string) {
	c.t.Helper()
	s = c.session("S")
	steer := c.sending(s.target(), "steer", 1, first, sendUnavailable)
	post = c.comment("steer", s.target())
	c.tried(steer, post)
	c.edit(post)
	steer.becomes(later)
	c.due(post)
	c.attemptReads(post, s.target(), 1, reads)
	return s, post
}

func retryShowsTheNewText(c *copiesCase, s *copiesSession, post string) {
	c.t.Helper()
	s.expect("one frame of the first attempt", "steer@S#1")
	c.retry(post, s.target(), "steer")
	c.attemptReads(post, s.target(), 2, "sent steer")
	s.expect("the edited text, by the Retry", "steer@S#2 retry n2 v1")
}
