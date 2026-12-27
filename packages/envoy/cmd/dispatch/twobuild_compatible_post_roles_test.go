//go:build twobuild

package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestFormCopiesThroughARole(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC08/btw is refused", run: func(c *copiesCase) {
			role := c.routeRole("R")
			c.routes(role)
			s := c.session("S")
			c.sending(s.target(), "btw", 1, sendRefused)
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "failed btw")
			c.idle()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.takes(role)
			s.expect("the Retry, then the role's copy", "steer@S#2 retry", "copy created []")
		}},
		{name: "FC08/btw's answer is lost", run: func(c *copiesCase) {
			role := c.routeRole("R")
			c.routes(role)
			s := c.session("S")
			btw := c.sending(s.target(), "btw", 1, sendLost)
			post := c.comment("btw", s.target())
			c.endsUnanswered(btw, post, 1)
			s.takes(role)
			s.expectOn("btw, then the role's copy", []string{"btw@S#1", "copy created [btw@S#1]"}, []string{"btw@S#1"})
		}},
		{name: "FC09", run: func(c *copiesCase) {
			role := c.issueRole("Y")
			holder := c.session("T")
			holder.takes(role)
			s := c.claimant("S")
			holder.stop()
			s.stop()
			btw := c.sending("role:"+role, "btw", 1, sendHeld)
			post := c.comment("btw", "role:"+role)
			c.endsUnanswered(btw, post, 1)
			btw.landHeld(c.t)
			s.takes(role)
			s.startsAgain()
			s.expectOn("S's copy, then the btw that S takes from T",
				[]string{"copy created [btw@Y#1]", "btw@Y#1"}, []string{"copy created [btw@Y#1]"})
		}},
		{name: "FC10/S0 is mentioned", run: func(c *copiesCase) {
			s0 := c.claimant("S0")
			s0.stop()
			steer := c.sending(s0.target(), "steer", 1, sendLost)
			post := c.comment("steer", s0.target())
			c.endsUnanswered(steer, post, 1)
			s := c.session("S")
			s.takesFrom(c.issueRole("X"), s0)
			s.expectOn("S replaces S0 before S0 reads",
				[]string{"steer@S0#1", "copy created [steer@S0#1]"}, []string{"steer@S0#1"})
		}},
		{name: "FC10/a role that S0 holds is mentioned", run: func(c *copiesCase) { replacedHolder(c, false) }},
		{name: "FC10/S takes the role's mail before it names S0", run: func(c *copiesCase) { replacedHolder(c, true) }},
		{name: "FC13/btw for S", hosts: onTheRecorder, run: func(c *copiesCase) {
			s := c.session("S")
			samePayloadAtEachTry(c, s, s.target(), "copy created [btw@S#1]")
		}},
		{name: "FC13/btw for a role that T holds", hosts: onTheRecorder, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			holder := c.session("T")
			holder.takes(role)
			samePayloadAtEachTry(c, holder, "role:"+role, "copy created [btw@Y#1]")
		}},
		{name: "FC18/btw is kept", run: func(c *copiesCase) { copyThenKeptSend(c, "btw") }},
		{name: "FC18/steer is kept", run: func(c *copiesCase) { copyThenKeptSend(c, "steer") }},
		{name: "FC20b/btw for S and steer for the role that S holds", run: func(c *copiesCase) {
			post, role, s := mentionedTwice(c, "btw", "steer")
			s.expectOn("one comment in two modes", []string{"btw@S#1", "steer@Y#1"}, []string{"btw@S#1"})
			c.retry(post, "role:"+role, "aside")
			c.attemptReads(post, "role:"+role, 2, "sent aside")
			s.expect("the role's Retry in aside", "aside@Y#2 retry")
			c.retry(post, s.target(), "aside")
			c.attemptReads(post, s.target(), 2, "sent aside")
			s.expect("S's Retry in aside", "aside@S#2 retry")
		}},
		{name: "FC20b/the Retry finds S on the current host", hosts: onTheOlderHost, run: func(c *copiesCase) {
			post, role, s := mentionedTwice(c, "btw", "steer")
			s.expect("the first of the two alone", "btw@S#1")
			s.startsOnTheCurrentHost()
			c.retry(post, "role:"+role, "aside")
			c.attemptReads(post, "role:"+role, 2, "sent aside")
			s.expect("the Retry in aside", "aside@Y#2 retry")
		}},
		{name: "FC20b/aside in place of btw", run: func(c *copiesCase) {
			_, _, s := mentionedTwice(c, "aside", "steer")
			s.expectOn("one comment in two modes", []string{"aside@S#1", "steer@Y#1"}, []string{"aside@S#1"})
		}},
		{name: "FC22", hosts: onTheRecorder, run: func(c *copiesCase) {
			post, _, s := answeredByTheHolder(c, map[string]any{"body": "I read it."}, http.StatusCreated, false)
			s.expect("the copy alone", "copy created [btw@Y#1]")
			c.attemptReads(post, "role:"+s.role, 1, "sent btw answered")
		}},
		{name: "FC23/on one host", run: func(c *copiesCase) {
			post, role, s := editNamesARole(c)
			s.takes(role)
			s.expectOn("the edit's kept steer", []string{"steer@Y#1 v1"}, nil)
			c.attemptTaken(post, "role:"+role, 1, "steer")
		}},
		{name: "FC23/S starts on the current host before it takes the role", hosts: onTheOlderHost, run: func(c *copiesCase) {
			_, role, s := editNamesARole(c)
			s.startsOnTheCurrentHost()
			s.takes(role)
			s.expect("the edit's kept steer", "steer@Y#1 v1")
		}},
		{name: "FC26/after btw's tries ended", hosts: onTheRecorder, run: func(c *copiesCase) {
			post, _, s := answeredByTheHolder(c, map[string]any{"error": "I cannot say."}, http.StatusOK, false)
			retryAfterTheError(c, s, post)
		}},
		{name: "FC26/before Dispatch recorded the send", hosts: onTheRecorder, run: func(c *copiesCase) {
			post, _, s := answeredByTheHolder(c, map[string]any{"error": "I cannot say."}, http.StatusOK, true)
			retryAfterTheError(c, s, post)
		}},
		{name: "FC28e", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			s := c.claimant("S")
			steer := c.sending("role:"+role, "steer", 1, sendLost)
			post := c.comment("steer", "role:"+role)
			c.tried(steer, post)
			c.lapse(post, "role:"+role, 1)
			if number := c.retry(post, "role:"+role, "aside"); number != 1 {
				c.t.Errorf("the Retry has the number %d, want that it takes the kept attempt over, 1", number)
			}
			c.due(post)
			c.attemptReads(post, "role:"+role, 1, "queued aside")
			s.expectOnce("the copy", "copy created [aside@Y#1 retry]", "copy created [steer@Y#1]")
			s.takes(role)
			s.expect("the Retry and not the first steer", "aside@Y#1 retry")
		}},
		{name: "FC29", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			s := c.claimant("S")
			post := c.comment("steer", "role:"+role)
			c.attemptReads(post, "role:"+role, 1, "queued steer")
			s.expect("the copy", "copy created [steer@Y#1]")
			s.startsAgain()
			s.takes(role)
			s.expect("the kept steer repeats the card")
			c.attemptTaken(post, "role:"+role, 1, "steer")
			c.retry(post, "role:"+role, "aside")
			c.attemptReads(post, "role:"+role, 2, "sent aside")
			s.expect("a Retry in aside", "aside@Y#2 retry")
		}},
		{name: "FC29b", hosts: onTheOlderHost, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			s := c.claimant("S")
			s.hostDoes("silence")
			post := c.comment("steer", "role:"+role)
			c.attemptReads(post, "role:"+role, 1, "queued steer")
			s.sees("copy created [steer@Y#1]")
			s.hostDoes("crash")
			c.idle()
			s.takes(role)
			s.startsAgain()
			s.expect("the copy and the steer that S's stopped program had shown")
		}},
		{name: "FC35/as written", run: func(c *copiesCase) {
			parent, role, s, f := followedThread(c)
			post := c.commentWith(map[string]any{"body": c.newText(), "reply_to": parent}, "steer", "role:"+role)
			c.attemptReads(post, "role:"+role, 1, "queued steer")
			s.expect("the claimant's copy", "copy created [steer@Y#1]")
			f.expect("the follower's copy", "copy created [steer@Y#1]")
			c.attemptReads(post, "role:"+role, 1, "queued steer")
		}},
		{name: "FC35/the mention stays kept", run: func(c *copiesCase) {
			role, s, f, post, release := followedAndKept(c)
			release()
			s.expect("S's copy", "copy created [steer@Y#1]")
			f.expect("the follower's copy", "copy created [steer@Y#1]")
			c.attemptReads(post, "role:"+role, 1, "queued steer")
		}},
		{name: "FC35/S took the role and gave it up", run: func(c *copiesCase) {
			role, s, f, _, release := followedAndKept(c)
			s.takes(role)
			s.sees("steer@Y#1")
			s.givesUp(role)
			release()
			s.expectOn("S's copy after the steer", []string{"copy created [steer@Y#1]"}, nil)
			f.expect("the follower's copy", "copy created [steer@Y#1]")
		}},
		{name: "FC35/T took the steer before S took the role", run: func(c *copiesCase) {
			role, s, f, _, release := followedAndKept(c)
			holder := c.session("T")
			holder.takes(role)
			holder.sees("steer@Y#1")
			holder.awaitDrained()
			s.takes(role)
			release()
			s.expect("S's copy", "copy created [steer@Y#1]")
			f.expect("the follower's copy", "copy created [steer@Y#1]")
		}},
		{name: "FC35/a comment from before the migration", before: keptBeforeTheMigration, run: func(c *copiesCase) {
			c.release()
			c.s.expect("no copy goes to S, as at main")
		}},
		{name: "FC35/S took the role before its copy of an older comment", before: keptBeforeTheMigration, run: func(c *copiesCase) {
			c.s.takes(c.s.role)
			c.s.sees("unmarked steer@Y#1")
			c.s.givesUp(c.s.role)
			c.release()
			c.s.expect("the mention alone, as at main")
		}},
	})
}

func replacedHolder(c *copiesCase, mailFirst bool) {
	c.t.Helper()
	role := c.issueRole("X")
	s0 := c.claimant("S0")
	s0.takes(role)
	s0.stop()
	steer := c.sending("role:"+role, "steer", 1, sendLost)
	post := c.comment("steer", "role:"+role)
	c.endsUnanswered(steer, post, 1)
	s := c.session("S")
	if mailFirst {
		s.takes(role)
	}
	s.takesFrom(role, s0)
	s.expectOn("S replaces the session that held the mentioned role",
		[]string{"steer@X#1", "copy created [steer@X#1]"}, []string{"steer@X#1"})
}

func samePayloadAtEachTry(c *copiesCase, reader *copiesSession, target, want string) {
	c.t.Helper()
	role, text := c.routeRole("R"), c.newText()
	h := c.session("H")
	h.takes(role)
	c.routes(role)
	copies := c.holdCopiesTo(h, text)
	btw := c.sending(target, "btw", 1, sendLost)
	post := c.commentWith(map[string]any{"body": text}, "btw", target)
	first := copies.refuse()
	c.tried(btw, post)
	c.retry(post, target, "steer")
	c.attemptReads(post, target, 2, "sent steer")
	second := copies.keep()
	if one, two := envelopePayload(c.t, first), envelopePayload(c.t, second); one != two {
		c.t.Errorf("the role's copy is %s at its first try and %s at its second, want the same bytes", one, two)
	}
	copies.land(second)
	c.expire(post, target, 1, "btw")
	h.expect("the role's copy", want)
	reader.expect("both sends", c.sendName("btw", target, 1, false, nil, 0), c.sendName("steer", target, 2, true, nil, 0))
}

func copyThenKeptSend(c *copiesCase, mode string) {
	c.t.Helper()
	role := c.issueRole("Y")
	s := c.claimant("S")
	post := c.comment(mode, "role:"+role)
	c.attemptReads(post, "role:"+role, 1, "queued "+mode)
	s.expect("the claimant's copy", "copy created ["+mode+"@Y#1]")
	s.takes(role)
	s.expectOn("the send that the copy names", []string{mode + "@Y#1"}, nil)
}

func mentionedTwice(c *copiesCase, named, held string) (post, role string, s *copiesSession) {
	c.t.Helper()
	role = c.issueRole("Y")
	s = c.session("S")
	s.takes(role)
	post = c.mixedModes(map[string]string{s.target(): named, "role:" + role: held}, s.target(), "role:"+role)
	c.attemptReads(post, s.target(), 1, "sent "+named)
	c.attemptReads(post, "role:"+role, 1, "sent "+held)
	return post, role, s
}

func editNamesARole(c *copiesCase) (post, role string, s *copiesSession) {
	c.t.Helper()
	role = c.issueRole("Y")
	s = c.claimant("S")
	post = c.comment("")
	c.idle()
	c.edit(post, "role:"+role)
	c.attemptReads(post, "role:"+role, 1, "queued steer")
	s.expect("both cards", "copy created []", "copy edited [steer@Y#1]")
	return post, role, s
}

func answeredByTheHolder(c *copiesCase, answer map[string]any, status int, beforeTheRecord bool) (post string, holder, s *copiesSession) {
	c.t.Helper()
	role := c.issueRole("Y")
	holder = c.session("T")
	holder.takes(role)
	s = c.claimant("S")
	s.role = role
	s.stop()
	btw := c.sending("role:"+role, "btw", 1, sendHeld)
	post = c.comment("btw", "role:"+role)
	c.tried(btw, post)
	if !beforeTheRecord {
		c.expire(post, "role:"+role, 1, "btw")
		c.idle()
	}
	btw.landHeld(c.t)
	holder.sees("btw@Y#1")
	if got := c.answers(holder, post, "role:"+role, 1, answer); got.status != status {
		c.t.Fatalf("the holder's answer to btw: %s, want %d", got, status)
	}
	if beforeTheRecord {
		btw.becomes(sendTaken)
		c.due(post)
		c.idle()
	}
	holder.awaitDrained()
	s.takes(role)
	s.startsAgain()
	return post, holder, s
}

func retryAfterTheError(c *copiesCase, s *copiesSession, post string) {
	c.t.Helper()
	s.expect("the copy", "copy created [btw@Y#1]")
	c.retry(post, "role:"+s.role, "btw")
	c.attemptReads(post, "role:"+s.role, 2, "sent btw")
	s.expect("the Retry after an error", "btw@Y#2 retry n2")
}

func followedThread(c *copiesCase) (parent, role string, s, f *copiesSession) {
	c.t.Helper()
	parent = c.comment("")
	c.idle()
	role = c.issueRole("Y")
	s, f = c.claimant("S"), c.session("F")
	c.person(http.MethodPut, "/api/v1/comments/"+parent+"/followers/"+f.id, map[string]any{}, http.StatusNoContent)
	c.idle()
	return parent, role, s, f
}

func followedAndKept(c *copiesCase) (role string, s, f *copiesSession, post string, release func()) {
	c.t.Helper()
	parent, role, s, f := followedThread(c)
	text := c.newText()
	release = c.holdCopiesTo(s, text).refuseEach()
	post = c.commentWith(map[string]any{"body": text, "reply_to": parent}, "steer", "role:"+role)
	c.attemptReads(post, "role:"+role, 1, "queued steer")
	return role, s, f, post, release
}

func keptBeforeTheMigration(c *copiesCase) {
	c.t.Helper()
	text, role := c.newText(), c.issueRole("Y")
	c.s = c.claimant("S")
	c.s.role = role
	c.release = c.copiesRig.holdCopies(c.t, contracts.LegacyAgentSubject(c.s.id), text).refuseEach()
	c.post = c.commentWith(map[string]any{"body": text}, "steer", "role:"+role)
	c.attemptReads(c.post, "role:"+role, 1, "queued steer")
}
