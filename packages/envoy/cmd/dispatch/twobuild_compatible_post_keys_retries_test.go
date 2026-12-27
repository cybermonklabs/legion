//go:build twobuild

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func movesTargetlessMessage(c *keysCase) {
	c.t.Helper()
	writesMessage(c.copiesCase)
}

// requireStreamNamesTarget checks the id that the stream stores a send under: two mentions of one
// message share its key, so only the target in the id keeps the stream from dropping the second.
func (c *keysCase) requireStreamNamesTarget(s *copiesSession, post, mode string) {
	c.t.Helper()
	stored, err := c.js.GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(s.id))
	if err != nil {
		c.t.Fatalf("read the last frame stored for %s: %v", s.label, err)
	}
	named := copiesTuple(c.t, "dispatch-send:v1:", post, s.target(), mode)
	if id := stored.Header.Get(natsgo.MsgIdHdr); !strings.Contains(id, named) {
		c.t.Errorf("the stream holds the %s send to %s under %q, want an id with %s", mode, s.label, id, spelledID(named))
	}
}

// ownedByTheMessage opens a Retry of a mirrored reply through the message route and keeps the relay
// from sending it, so that a comment Retry meets the message's pending attempt.
func ownedByTheMessage(c *keysCase, lapsed bool) {
	c.t.Helper()
	s := c.session("S")
	reply := c.failedRelease1Reply("btw", s.target())
	c.requireMessageTarget(reply, s.target())
	c.putOff(reply, 2)
	requireNumber(c.copiesCase, "the message Retry", c.other().messageRetry(reply, "steer"), 2)
	c.requireAddresses("after the message Retry", reply, "1=S/1", "2=S/2")
	if kinds := readCopiesRow[[]string](c.t, c.copiesRig, "the intents of the message's Retry", `
		select array_agg(post_kind || ' ' || state || ' under ' || dedupe_id) from delivery_intents where post_id = $1 and attempt = 2
	`, reply); !slices.Equal(kinds, []string{"message pending under " + reply + ":steer"}) {
		c.t.Fatalf("the message's Retry has the intents %q, want one pending message intent under %s:steer", kinds, reply)
	}
	var leftOut []string
	if lapsed {
		c.lapse(reply, s.target(), 2)
	} else {
		leftOut = []string{"claimed_at"}
	}
	if free := readCopiesRow[bool](c.t, c.copiesRig, "whether the message attempt's claim has lapsed", `
		select claimed_at < now() - interval '1 hour' from comment_deliveries where comment_id = $1 and attempt = 2 and state = 'pending'
	`, reply); free != lapsed {
		c.t.Fatalf("the claim of the message's attempt has lapsed: %t, want %t", free, lapsed)
	}

	before := c.attemptRows(reply, s.target(), 2, leftOut...)
	requireNumber(c.copiesCase, "the comment Retry beside the message's attempt", c.retry(reply, s.target(), "steer"), 3)
	c.requireSameRows("the comment Retry", before, c.attemptRows(reply, s.target(), 2, leftOut...))
	c.requireAddresses("after the comment Retry", reply, "1=S/1", "2=S/2", "3=S/3")
	c.due(reply)
	c.idle()
	c.attemptTaken(reply, s.target(), 2, "steer")
	c.attemptTaken(reply, s.target(), 3, "steer")
	mention := c.underMessageKeys(reply, s.target(), c.eventKey(reply, "comment.created"))
	c.requireSendsInAnyOrder("both Retries", reply, mention.retry(2, "steer"), mention.retry(3, "steer"))
	s.expectOnce("both Retries", "steer@S#2 retry", "steer@S#3 retry")
}

func TestPostKeysOfRetriesBesideRelease1(t *testing.T) {
	runKeysRows(t, []keysRow{
		{name: "BK1/C", run: func(c *keysCase) {
			s := c.session("S")
			c.sending(s.target(), "btw", 1, sendRefused)
			post := c.release1Comment("btw", s.target())
			c.requireForm("once written", post, "comment")
			attemptSettles(c.copiesCase, post, s.target(), 1, "failed btw")
			s.expect("the refused btw")
			mention := c.underMentionKey(post, s.target(), "btw", c.eventKey(post, "comment.created"))
			requireNumber(c.copiesCase, "the steer Retry", c.retry(post, s.target(), "steer"), 2)
			attemptSettles(c.copiesCase, post, s.target(), 2, "sent steer")
			requireNumber(c.copiesCase, "the btw Retry", c.other().retry(post, s.target(), "btw"), 3)
			attemptSettles(c.other(), post, s.target(), 3, "sent btw")
			c.requireSends("the comment's Retries", post, mention.first("btw"), mention.retry(2, "steer"), mention.retry(3, "btw"))
			s.expect("each Retry once", "steer@S#2 retry", "btw@S#3 retry")
		}},
		{name: "BK1/R", before: movesTargetlessMessage, run: func(c *keysCase) {
			s := c.session("S")
			reply := c.release1Reply("btw", s.target())
			attemptSettles(c.copiesCase, reply, s.target(), 1, "sent btw")
			s.expect("the reply's btw", "btw@S#1")
			mention := c.underMessageKeys(reply, s.target(), c.eventKey(reply, "comment.created"))
			requireNumber(c.copiesCase, "the same-mode Retry", c.other().retry(reply, s.target(), "btw"), 2)
			attemptSettles(c.other(), reply, s.target(), 2, "sent btw duplicate")
			c.requireSends("the same-mode Retry", reply, mention.first("btw"), mention.retry(2, "btw"))
			s.expect("nothing again")
		}},
		{name: "BK1/M", before: movesTargetlessMessage, run: func(c *keysCase) {
			s := c.session("S")
			c.requireForm("once moved", c.post, "message")
			c.requireMessageTarget(c.post, "none")
			c.edit(c.post, s.target())
			attemptSettles(c.copiesCase, c.post, s.target(), 1, "sent steer")
			mention := c.underMessageKeys(c.post, s.target(), c.eventKey(c.post, "comment.edited"))
			c.requireSends("the mention that an edit gives", c.post, mention.first("steer"))
			c.requireStreamNamesTarget(s, c.post, "steer")
			c.requireMessageTarget(c.post, "none")
			for _, through := range []*copiesCase{c.copiesCase, c.other()} {
				answer := through.dispatch.send(c.t, http.MethodPost, "/api/v1/messages/"+c.post+"/deliveries",
					jsonBody(c.t, map[string]string{"delivery": "btw"}), asUser(dispatchTestLogin))
				if answer.status != http.StatusNotFound || answer.code() != "MESSAGE_NOT_FOUND" {
					c.t.Errorf("the message Retry of a message with no target answers %s, want 404 MESSAGE_NOT_FOUND", answer)
				}
			}
			c.requireAddresses("after the refused Retries", c.post, "1=S/1")
			requireNumber(c.copiesCase, "the comment Retry", c.other().retry(c.post, s.target(), "btw"), 2)
			attemptSettles(c.other(), c.post, s.target(), 2, "sent btw")
			c.requireSends("the comment Retry", c.post, mention.first("steer"), mention.retry(2, "btw"))
			c.requireStreamNamesTarget(s, c.post, "btw")
			s.expect("each mode once", "steer@S#1 v1", "btw@S#2 retry v1")
		}},
		{name: "BK1/R4", before: movesTargetlessMessage, run: func(c *keysCase) {
			s := c.session("S")
			reply := c.release1Reply("")
			c.requireMessageTarget(reply, "none")
			c.edit(reply, s.target())
			attemptSettles(c.copiesCase, reply, s.target(), 1, "sent steer")
			c.requireMessageTarget(reply, s.target())
			mention := c.underMessageKeys(reply, s.target(), c.eventKey(reply, "comment.edited"))
			requireNumber(c.copiesCase, "the message Retry", c.other().messageRetry(reply, "btw"), 2)
			attemptSettles(c.other(), reply, s.target(), 2, "sent btw")
			c.requireSends("a reply that an edit gives a mention", reply, mention.first("steer"), mention.retry(2, "btw"))
			s.expect("each mode once", "steer@S#1 v1", "btw@S#2 retry v1")
		}},
		{name: "BK1/R3", before: movesTargetlessMessage, run: func(c *keysCase) {
			s := c.session("S")
			reply := c.commentWith(map[string]any{"body": c.newText(), "reply_to": c.post}, "btw", s.target())
			c.requireForm("once written", reply, "message")
			c.requireMessageTarget(reply, s.target())
			attemptSettles(c.copiesCase, reply, s.target(), 1, "sent btw")
			mention := c.underMessageKeys(reply, s.target(), c.eventKey(reply, "comment.created"))
			c.requireSends("the reply's first send", reply, mention.first("btw"))
			requireNumber(c.copiesCase, "the same-mode Retry", c.other().retry(reply, s.target(), "btw"), 2)
			attemptSettles(c.other(), reply, s.target(), 2, "sent btw duplicate")
			c.requireSends("the same-mode Retry", reply, mention.first("btw"), mention.retry(2, "btw"))
			s.expect("the reply once", "btw@S#1")
		}},
		{name: "BK8/a live claim", before: movesTargetlessMessage, run: func(c *keysCase) { ownedByTheMessage(c, false) }},
		{name: "BK8/a lapsed claim", before: movesTargetlessMessage, run: func(c *keysCase) { ownedByTheMessage(c, true) }},
	})
}
