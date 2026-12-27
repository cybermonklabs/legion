//go:build twobuild

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/listenertest"
)

func TestFormCopiesAcrossARestart(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC19/an unread btw", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S")
			btw, _ := shownItsCopy(c, s, "btw")
			s.startsOnTheCurrentHost()
			btw.landHeld(c.t)
			s.expect("btw lands after S started on the current host", "btw@S#1")
		}},
		{name: "FC19/an unread steer", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S")
			steer, _ := shownItsCopy(c, s, "steer")
			s.startsOnTheCurrentHost()
			steer.landHeld(c.t)
			s.expect("steer lands after S started on the current host", "steer@S#1")
		}},
		{name: "FC19/an edit whose card is held", hosts: onTheOlderHost, run: func(c *copiesCase) { retryAfterAnUnreadEdit(c, "") }},
		{name: "FC19/an edit behind what a frame carries", hosts: onTheOlderHost, run: func(c *copiesCase) {
			retryAfterAnUnreadEdit(c, strings.Repeat("The same long note goes on here. ", 1000))
		}},
		{name: "FC19/the edit's card first", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S")
			_, post := shownItsCopy(c, s, "steer")
			s.startsOnTheCurrentHost()
			c.edit(post)
			c.idle()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("the edit's card, then the Retry", "copy edited", "steer@S#2 retry v1")
		}},
		{name: "FC19/btw taken in place of the copy", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.session("S")
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "sent btw")
			s.expect("btw's card", "btw@S#1")
			s.stop()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.startsOnTheCurrentHost()
			s.expect("the unread Retry", "steer@S#2 retry")
		}},
		{name: "FC19/a later try goes to the role's earlier holder", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			holder := c.session("T")
			holder.takes(role)
			holder.stop()
			btw := c.sending("role:"+role, "btw", 1, sendLost, sendUnavailable)
			post := c.comment("btw", "role:"+role)
			c.tried(btw, post)
			s := c.session("S")
			s.takes(role)
			s.sees("btw@Y#1")
			s.stop()
			btw.becomes(sendTaken)
			c.due(post)
			c.attemptReads(post, "role:"+role, 1, "sent btw duplicate")
			s.startsOnTheCurrentHost()
			s.expect("the stream drops the later try")
		}},
		{name: "FC19/a later try of a kept steer goes to S", run: func(c *copiesCase) {
			role := c.issueRole("Y")
			steer := c.sending("role:"+role, "steer", 1, sendLost, sendUnavailable)
			post := c.comment("steer", "role:"+role)
			c.tried(steer, post)
			s := c.session("S")
			s.takes(role)
			s.sees("steer@Y#1")
			c.edit(post)
			steer.becomes(sendTaken)
			c.due(post)
			c.attemptReads(post, "role:"+role, 1, "sent steer")
			s.expectOn("the later try has the id of the first", []string{"steer@Y#1"}, nil)
			c.retry(post, "role:"+role, "steer")
			c.attemptReads(post, "role:"+role, 2, "sent steer")
			s.expect("the Retry has the new text", "steer@Y#2 retry n2 v1")
		}},
		{name: "FC19/the copy is held until S has taken btw and started again", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s, fail := takenBeforeItsCopy(c, "btw")
			s.startsOnTheCurrentHost()
			fail()
			s.expect("the copy names the btw that S took", "copy created [btw@S#1]")
		}},
		{name: "FC20/from the current host to an older one", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.claimant("S")
			s.stop()
			s.rule = listenertest.Received
			s.start()
			btw := c.sending(s.target(), "btw", 1, sendLost)
			post := c.comment("btw", s.target())
			s.sees("btw@S#1")
			s.stop()
			c.endsUnanswered(btw, post, 1)
			s.rule = listenertest.Done
			s.startsWithoutTheRules()
			s.expectAll("each frame has its event's own id and key", "btw@S#1", "copy created [btw@S#1]")
		}},
		{name: "FC20/from an older host to the current one, btw", hosts: onTheOlderHost, run: func(c *copiesCase) { takenThenOnTheCurrentHost(c, "btw") }},
		{name: "FC20/from an older host to the current one, steer", hosts: onTheOlderHost, run: func(c *copiesCase) { takenThenOnTheCurrentHost(c, "steer") }},
		{name: "FC27/btw", hosts: onTheOlderHost, run: func(c *copiesCase) { takenThenOnTheSameHost(c, "btw") }},
		{name: "FC27/steer", hosts: onTheOlderHost, run: func(c *copiesCase) { takenThenOnTheSameHost(c, "steer") }},
		{name: "FC27b/no mention", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S", c.topic())
			c.comment("")
			s.expectOnce("the topic's frame or the claimant's copy", "topic created", "copy created []")
		}},
		{name: "FC27b/btw is refused", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S", c.topic())
			refusedBesideTheCopy(c, s, "btw", c.newText())
			s.expectOnce("the topic's frame or the claimant's copy", "topic created", "copy created []")
		}},
		{name: "FC27b/S starts again between the two", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s, text := c.claimant("S", c.topic()), c.newText()
			copies := c.holdCopiesTo(s, text)
			c.commentWith(map[string]any{"body": text}, "")
			held := copies.keep()
			s.expect("the topic's frame", "topic created")
			s.startsAgain()
			copies.land(held)
			s.expect("the copy after the restart")
		}},
		{name: "FC28d", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S")
			s.hostDoes("silence")
			btw := c.sending(s.target(), "btw", 1, sendLost)
			post := c.comment("btw", s.target())
			s.sees("btw@S#1")
			s.hostDoes("crash")
			c.endsUnanswered(btw, post, 1)
			s.startsAgain()
			s.expect("the card that the listener did not hear of")
		}},
		{name: "FC28g", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S")
			s.hostDoes("silence")
			steer := c.sending(s.target(), "steer", 1, sendLost)
			post := c.comment("steer", s.target())
			s.sees("steer@S#1")
			s.awaitUnheard()
			s.hostDoes("speak")
			c.endsUnanswered(steer, post, 1)
			s.expect("steer comes again, and its copy")
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer duplicate")
			s.expect("a Retry that the stream drops")
		}},
		{name: "FC28i", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			s0 := c.claimant("S0")
			post := c.comment("steer", "role:"+role)
			c.attemptReads(post, "role:"+role, 1, "queued steer")
			s0.expect("the claimant's copy", "copy created [steer@Y#1]")
			s0.stop()
			s := c.session("S")
			s.takesFrom(role, s0)
			s.expect("a new conversation takes the kept steer", "steer@Y#1")
		}},
		{name: "FC28j", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			s0 := c.claimant("S0")
			steer := c.sending(s0.target(), "steer", 1, sendLost)
			post := c.mixedModes(map[string]string{s0.target(): "steer", "role:" + role: "aside"}, s0.target(), "role:"+role)
			s0.sees("steer@S0#1")
			s0.awaitDrained()
			s0.stop()
			c.endsUnanswered(steer, post, 1)
			c.attemptReads(post, "role:"+role, 1, "queued aside")
			s := c.session("S")
			s.takesFrom(role, s0)
			s.expectOnce("a new conversation", "aside@Y#1", "copy created [aside@Y#1, steer@S0#1]")
		}},
		{name: "FC28m", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.session("S")
			s.stop()
			s.rule = listenertest.Received
			s.start()
			post := c.comment("steer", s.target())
			c.attemptReads(post, s.target(), 1, "sent steer")
			s.sees("steer@S#1")
			s.stop()
			s.rule = listenertest.Done
			s.startsWithoutTheRules()
			s.expect("steer comes again under its event's own id and key", "steer@S#1")
		}},
		{name: "FC28n/btw lands after its answer", hosts: onTheRecorder, run: func(c *copiesCase) {
			s, btw, post := answeredFromTheCopy(c)
			btw.landHeld(c.t)
			s.startsWithoutTheRules()
			s.expect("btw comes to an older host", "btw@S#1")
			c.attemptReads(post, s.target(), 1, "sent btw answered")
			c.hasNoLine(post, s.target(), 1)
			c.retry(post, s.target(), "btw")
			c.attemptReads(post, s.target(), 2, "sent btw duplicate")
			s.expect("the Retry of an answered question")
		}},
		{name: "FC28n/btw never reaches the stream", hosts: onTheRecorder, run: func(c *copiesCase) {
			s, _, post := answeredFromTheCopy(c)
			c.retry(post, s.target(), "btw")
			c.attemptReads(post, s.target(), 2, "sent btw duplicate")
			s.expect("the Retry of an answered question")
			if sends := c.front.sentOf(post); slices.ContainsFunc(sends, func(send frontSend) bool { return send.attempt == 2 }) {
				c.t.Errorf("Dispatch sent %+v, want no send of the Retry", sends)
			}
		}},
		{name: "FC28n/the comment is edited after the answer", hosts: onTheRecorder, run: func(c *copiesCase) {
			s, _, post := answeredFromTheCopy(c)
			c.edit(post)
			c.idle()
			c.retry(post, s.target(), "btw")
			c.attemptReads(post, s.target(), 2, "sent btw")
			s.expect("the edit's card and the question with the new text", "copy edited", "btw@S#2 retry v1")
		}},
		{name: "FC28o/one mention", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S")
			s.hostDoes("give-back")
			steer := c.sending(s.target(), "steer", 1, sendLost)
			post := c.comment("steer", s.target())
			c.endsUnanswered(steer, post, 1)
			s.expectOnce("the copy, or the steer that comes again", "steer@S#1", "copy created [steer@S#1]")
		}},
		{name: "FC28o/a second mention, of a role that S holds", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			s := c.claimant("S")
			s.takes(role)
			s.expect("the role has no message")
			s.hostDoes("give-back")
			steer := c.sending(s.target(), "steer", 1, sendLost)
			post := c.comment("steer", s.target(), "role:"+role)
			c.tried(steer, post)
			c.expire(post, s.target(), 1, "steer")
			c.attemptReads(post, "role:"+role, 1, "sent steer")
			s.expectOnce("one of the two, or the copy", "steer@S#1", "steer@Y#1", "copy created [steer@Y#1, steer@S#1]")
		}},
		{name: "FC28p/T gives btw back unread", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			holder := c.claimant("T")
			holder.takes(role)
			holder.expect("the role has no message")
			holder.stop()
			btw := c.sending("role:"+role, "btw", 1, sendLost)
			post := c.comment("btw", "role:"+role)
			c.endsUnanswered(btw, post, 1)
			u := c.session("U")
			u.takes(role)
			u.expect("btw moves to U", "btw@Y#1")
			holder.startsAgain()
			holder.expect("T's own copy", "copy created [btw@Y#1]")
		}},
		{name: "FC28p/T shows btw and stops before the listener hears it", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			holder := c.claimant("T")
			holder.takes(role)
			holder.expect("the role has no message")
			holder.hostDoes("silence")
			btw := c.sending("role:"+role, "btw", 1, sendLost)
			post := c.comment("btw", "role:"+role)
			holder.sees("btw@Y#1")
			holder.hostDoes("crash")
			c.endsUnanswered(btw, post, 1)
			u := c.session("U")
			u.takes(role)
			u.expect("btw moves to U", "btw@Y#1")
			holder.startsAgain()
			holder.expect("nothing more on T")
		}},
	})
}

func shownItsCopy(c *copiesCase, s *copiesSession, mode string) (held *sendRule, post string) {
	c.t.Helper()
	held = c.sending(s.target(), mode, 1, sendHeld)
	post = c.comment(mode, s.target())
	c.endsUnanswered(held, post, 1)
	s.expect("the claimant's copy", "copy created ["+mode+"@S#1]")
	return held, post
}

func retryAfterAnUnreadEdit(c *copiesCase, before string) {
	c.t.Helper()
	s := c.claimant("S")
	s.expect("no message yet")
	steer := c.sending(s.target(), "steer", 1, sendHeld)
	post := c.commentWith(map[string]any{"body": before + c.newText()}, "steer", s.target())
	c.endsUnanswered(steer, post, 1)
	s.expect("the claimant's copy", "copy created [steer@S#1]")
	s.stop()
	cards := c.holdCopiesTo(s, `comment.edited`)
	c.editTo(post, before+c.newText())
	card := cards.keep()
	c.idle()
	c.retry(post, s.target(), "steer")
	c.attemptReads(post, s.target(), 2, "sent steer")
	s.startsOnTheCurrentHost()
	cards.land(card)
	s.expect("the Retry of the new text, then its card", "steer@S#2 retry v1", "copy edited")
}

func takenBeforeItsCopy(c *copiesCase, mode string) (s *copiesSession, fail func()) {
	c.t.Helper()
	s = c.claimant("S")
	send := c.sending(s.target(), mode, 1, sendLost)
	post := c.comment(mode, s.target())
	s.sees(mode + "@S#1")
	s.awaitDrained()
	s.stop()
	return s, func() { c.endsUnanswered(send, post, 1) }
}

func takenThenOnTheCurrentHost(c *copiesCase, mode string) {
	c.t.Helper()
	s, fail := takenBeforeItsCopy(c, mode)
	fail()
	s.startsOnTheCurrentHost()
	s.expect("the copy names the send that S took", "copy created ["+mode+"@S#1]")
}

func takenThenOnTheSameHost(c *copiesCase, mode string) {
	c.t.Helper()
	s, fail := takenBeforeItsCopy(c, mode)
	fail()
	s.startsAgain()
	s.expect("the copy of a send that S took")
}

func answeredFromTheCopy(c *copiesCase) (s *copiesSession, btw *sendRule, post string) {
	c.t.Helper()
	s = c.claimant("S")
	btw, post = shownItsCopy(c, s, "btw")
	if answer := c.answers(s, post, s.target(), 1, map[string]any{"body": "I read it."}); answer.status != http.StatusCreated {
		c.t.Fatalf("S's answer to the btw that its copy names: %s, want 201", answer)
	}
	c.attemptReads(post, s.target(), 1, "sent btw answered")
	return s, btw, post
}
