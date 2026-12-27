//go:build twobuild

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFormCopiesPastAKeepsTime(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC08/btw is refused and the role's copy is kept again", run: func(c *copiesCase) {
			role := c.routeRole("R")
			c.routes(role)
			s := c.session("S")
			c.sending(s.target(), "btw", 1, sendRefused)
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "failed btw")
			c.idle()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			c.keepsAgain(role)
			s.takes(role)
			s.expect("the Retry, then the role's copy", "steer@S#2 retry", "copy created []")
		}},
		{name: "FC08/btw's answer is lost and the role's copy is kept again", run: func(c *copiesCase) {
			role := c.routeRole("R")
			c.routes(role)
			s := c.session("S")
			btw := c.sending(s.target(), "btw", 1, sendLost)
			post := c.comment("btw", s.target())
			c.endsUnanswered(btw, post, 1)
			c.keepsAgain(role)
			s.takes(role)
			s.expectOn("btw, then the role's copy", []string{"btw@S#1", "copy created [btw@S#1]"}, []string{"btw@S#1"})
		}},
		{name: "FC25/kept again before the first copy's notice", run: func(c *copiesCase) {
			role := c.issueRole("Y")
			steer := c.sending("role:"+role, "steer", 1, sendLost, sendUnavailable)
			post := c.comment("steer", "role:"+role)
			c.tried(steer, post)
			first := c.awaitKeepsEnd(role)
			steer.becomes(sendTaken)
			c.due(post)
			c.attemptReads(post, "role:"+role, 1, "queued steer")
			c.awaitNoticeRead(role, first.Sequence)
			c.attemptReads(post, "role:"+role, 1, "queued steer")
			s := c.session("S")
			s.takes(role)
			s.expect("the send once", "steer@Y#1")
		}},
		{name: "FC25/no second keep", hosts: onTheRecorder, run: func(c *copiesCase) {
			role, post := keptAtItsSecondTry(c)
			first := c.awaitKeepsEnd(role)
			c.tellRole(role)
			c.awaitNoticeRead(role, first.Sequence)
			c.attemptReads(post, "role:"+role, 1, "failed steer")
		}},
		{name: "FC25/put back on the lane after a drain", hosts: onTheRecorder, run: func(c *copiesCase) {
			role, post := keptAtItsSecondTry(c)
			first := c.lastKept(role)
			unread := c.session("T")
			unread.stop()
			unread.claimsRole(role, nil)
			c.awaitStored(contracts.LegacyAgentSubject(unread.id), post)
			taker := c.unstarted("U")
			taker.modes = []string{"aside"}
			taker.start()
			taker.claimsRole(role, nil)
			c.awaitStored(bus.KeptExpiredSubject(role), post)
			ended, err := c.js.GetLastMsg(bus.Stream, bus.KeptExpiredSubject(role))
			if err != nil {
				c.t.Fatalf("read the notice of the copy that was put back: %v", err)
			}
			var notice bus.KeptCopyExpiry
			c.decode("the notice of the copy that was put back", ended.Data, &notice)
			if notice.Sequence <= first.Sequence {
				c.t.Errorf("the notice names the copy at %d, want one put back after the first, at %d", notice.Sequence, first.Sequence)
			}
			c.awaitNoticeRead(role, notice.Sequence)
			c.attemptReads(post, "role:"+role, 1, "failed steer")
		}},
		{name: "FC36/Dispatch keeps the copy again before S claims the role", before: writesMessage, run: func(c *copiesCase) {
			lateHolder(c, func(c *copiesCase, s *copiesSession, role, _ string, edit func()) {
				edit()
				c.idle()
				c.keepsAgain(role)
				s.takes(role)
			})
		}},
		{name: "FC36/Dispatch forwards the copy at its expiry", before: writesMessage, run: func(c *copiesCase) {
			lateHolder(c, func(c *copiesCase, s *copiesSession, role, _ string, edit func()) {
				edit()
				c.idle()
				first := c.awaitKeepsEnd(role)
				s.claimsRole(role, nil)
				c.awaitNoticeRead(role, first.Sequence)
			})
		}},
	}, fmt.Sprintf("main.roleKeepWindowBuild=%s", copiesShortKeep))
}

func keptAtItsSecondTry(c *copiesCase) (role, post string) {
	c.t.Helper()
	role = c.issueRole("Y")
	c.sending("role:"+role, "steer", 1, sendLost, sendTaken)
	post = c.comment("steer", "role:"+role)
	c.attemptReads(post, "role:"+role, 1, "queued steer")
	return role, post
}

func (c *copiesCase) lastKept(role string) *natsgo.RawStreamMsg {
	c.t.Helper()
	kept, err := c.js.GetLastMsg(bus.Stream, bus.KeptRoleSubject(role))
	if err != nil {
		c.t.Fatalf("read the last copy kept for %s: %v", c.names["role:"+role], err)
	}
	return kept
}

func (c *copiesCase) awaitEndOf(kept *natsgo.RawStreamMsg) {
	c.t.Helper()
	testwait.Until(c.t, "a kept copy's time to pass", func() (time.Duration, bool) {
		left := time.Until(kept.Time.Add(copiesShortKeep))
		return left, left < 0
	})
}

func (c *copiesCase) awaitKeepsEnd(role string) *natsgo.RawStreamMsg {
	c.t.Helper()
	kept := c.lastKept(role)
	c.awaitEndOf(kept)
	return kept
}

func (c *copiesCase) awaitNoticeRead(role string, sequence uint64) {
	c.t.Helper()
	subject := bus.KeptExpiredSubject(role)
	c.awaitStored(subject, fmt.Sprintf(`"sequence":%d,`, sequence))
	notice, err := c.js.GetLastMsg(bus.Stream, subject)
	if err != nil {
		c.t.Fatalf("read the notice of the copy at %d: %v", sequence, err)
	}
	testwait.Until(c.t, "Dispatch to read the notice of a kept copy's end", func() (int64, bool) {
		c.exec(c.t, "wake the event pass", `select pg_notify('dispatch_events', '')`)
		read := readCopiesRow[int64](c.t, c.copiesRig, "how far Dispatch read the notices",
			`select coalesce(max(sequence), 0) from outbox_kept_expiry_cursor`)
		return read, read >= int64(notice.Sequence)
	})
}

func (c *copiesCase) keepsAgain(role string) {
	c.t.Helper()
	first := c.awaitKeepsEnd(role)
	c.tellRole(role)
	c.awaitNoticeRead(role, first.Sequence)
	testwait.Until(c.t, "Dispatch to keep the copy again", func() (string, bool) {
		stored, err := c.js.GetLastMsg(bus.Stream, bus.KeptRoleSubject(role))
		if err != nil {
			return err.Error(), false
		}
		id := stored.Header.Get(natsgo.MsgIdHdr)
		return id, strings.HasSuffix(id, ":attempt:2")
	})
}
