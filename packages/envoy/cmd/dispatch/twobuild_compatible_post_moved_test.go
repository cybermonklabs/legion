//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFormCopiesInAMovedThread(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC16", before: writesMessage, run: func(c *copiesCase) {
			s := c.claimant("S")
			btw := c.sending(s.target(), "btw", 1, sendTimesOut)
			reply := c.release1Reply("btw", s.target())
			c.endsUnanswered(btw, reply, 1)
			c.retry(reply, s.target(), "steer")
			c.attemptReads(reply, s.target(), 2, "sent steer")
			s.expectOn("a release-1 reply that mentions S",
				[]string{"btw@S#1", "copy created [btw@S#1]", "steer@S#2 retry"},
				[]string{"btw@S#1", "steer@S#2 retry"})
		}},
		{name: "FC16c", before: writesMessage, run: func(c *copiesCase) {
			s := c.claimant("S")
			c.release1Reply("steer")
			s.expect("a release-1 reply that mentions no one", "copy created")
		}},
		{name: "FC36/S claims the role once the copy is on its lane", before: writesMessage, run: func(c *copiesCase) {
			lateHolder(c, claimsOnceKept)
		}},
		{name: "FC36/the steer comes first", before: writesMessage, run: func(c *copiesCase) {
			role, s, steer, _ := roleWithALateHolder(c)
			editThatMentions(c, s, steer)
			c.idle()
			steer.landHeld(c.t)
			s.sees("steer@S#1 v1")
			s.takes(role)
			s.expectOn("the copy of a text that S has", []string{"copy edited [steer@S#1]"}, nil)
		}},
		{name: "FC36/Dispatch hands the copy over itself", before: writesMessage, run: func(c *copiesCase) {
			lateHolder(c, handedOverByDispatch)
		}},
		{name: "FC36/the holder has not read the copy when S takes the role", before: writesMessage, run: func(c *copiesCase) {
			lateHolder(c, takenFromAnUnreadHolder)
		}},
		{name: "FC36/the holder is gone and the listener hands S its copy", before: writesMessage, run: func(c *copiesCase) {
			lateHolder(c, handedOverFromAGoneHolder)
		}},
		{name: "FC37/a reply that mentions S and T", before: writesMessage, run: func(c *copiesCase) {
			u := c.session("T")
			replyToALateHolder(c, "copy created [steer@S#1, steer@T#1]", u.target())
			u.expect("T's own mention", "steer@T#1")
		}},
		{name: "FC37/a reply that mentions S alone", before: writesMessage, run: func(c *copiesCase) {
			replyToALateHolder(c, "copy created [steer@S#1]")
		}},
		{name: "FC38/edits through the comment route", before: writesMessage, run: func(c *copiesCase) {
			twoEditsThatMention(c, func(target string) { c.edit(c.post, target) })
		}},
		{name: "FC38/edits that release 1 writes", before: writesMessage, run: func(c *copiesCase) {
			twoEditsThatMention(c, func(target string) { c.release1Edit(c.post, target) })
		}},
		{name: "FC38/a message to S and an edit that adds the role", before: writesMessageToS, run: func(c *copiesCase) {
			role := c.issueRole("Y")
			c.s.takes(role)
			c.s.expect("the message from before the migration", "unmarked steer@S#1")
			c.edit(c.post, "role:"+role)
			c.attemptReads(c.post, "role:"+role, 1, "sent steer")
			c.s.expect("the edit's mention of the role", "steer@Y#1 v1")
		}},
		{name: "FC38/a message to S and an edit whose send the base takes for owed", before: writesMessageToS, run: editIsNotAdopted},
		{name: "FC39/a Retry of an edit's mention through the comment route", before: writesMessage, run: func(c *copiesCase) {
			s := c.session("S")
			steer := c.sending(s.target(), "steer", 1, sendLost)
			c.edit(c.post, s.target())
			c.endsUnanswered(steer, c.post, 1)
			c.retry(c.post, s.target(), "steer")
			c.attemptReads(c.post, s.target(), 2, "sent steer duplicate")
			s.expect("the text once", "steer@S#1 v1")
		}},
		{name: "FC39/a Retry of a reply through the message route", before: writesMessage, run: func(c *copiesCase) {
			s := c.session("S")
			steer := c.sending(s.target(), "steer", 1, sendLost)
			reply := c.release1Reply("steer", s.target())
			c.endsUnanswered(steer, reply, 1)
			c.messageRetry(reply, "steer")
			c.attemptReads(reply, s.target(), 2, "sent steer duplicate")
			s.expect("the text once", "steer@S#1")
		}},
		{name: "FC39/two numbers", before: writesMessage, run: retryWithTwoNumbers},
		{name: "FC40/a comment, the topic's frame first", before: writesMessage, run: func(c *copiesCase) { topicFirst(c, writtenComment) }},
		{name: "FC40/a comment, the steer first", before: writesMessage, run: func(c *copiesCase) { steerFirst(c, writtenComment) }},
		{name: "FC40/a reply in the moved thread, the topic's frame first", before: writesMessage, run: func(c *copiesCase) { topicFirst(c, writtenReply) }},
		{name: "FC40/a reply in the moved thread, the steer first", before: writesMessage, run: func(c *copiesCase) { steerFirst(c, writtenReply) }},
		{name: "FC40/a post of release 1's message route, the topic's frame first", before: writesMessage, run: func(c *copiesCase) { topicFirst(c, writtenByRelease1) }},
		{name: "FC40/a post of release 1's message route, the steer first", before: writesMessage, run: func(c *copiesCase) { steerFirst(c, writtenByRelease1) }},
		{name: "FC40/a targeted message of the base", before: writesMessage, run: targetedMessage},
		{name: "FC41/the topic's frame after the error", hosts: onTheRecorder, before: writesMessage, run: func(c *copiesCase) {
			s, post, land := btwBeforeTheTopic(c)
			c.requireError(s, post)
			land()
			s.expect("the topic's frame", "topic created")
		}},
		{name: "FC41/the topic's frame while the question runs", hosts: onTheRecorder, before: writesMessage, run: func(c *copiesCase) {
			s, post, land := btwBeforeTheTopic(c)
			land()
			s.expect("the topic's frame", "topic created")
			c.requireError(s, post)
		}},
		{name: "FC42/the copy first", before: writesMessage, run: func(c *copiesCase) {
			role, s, steer := copyWithNoList(c)
			s.takes(role)
			s.sees("copy edited")
			steer.landHeld(c.t)
			s.expectOn("the steer after a copy with no list", []string{"steer@S#1 v1"}, nil)
			c.release1Edit(c.post)
			s.expect("a later edit that mentions no one", "copy edited")
		}},
		{name: "FC42/the steer first", before: writesMessage, run: func(c *copiesCase) {
			role, s, steer := copyWithNoList(c)
			steer.landHeld(c.t)
			s.sees("steer@S#1 v1")
			s.takes(role)
			s.expectOn("the copy with no list after the steer", []string{"copy edited"}, nil)
			c.release1Edit(c.post)
			s.expect("a later edit that mentions no one", "copy edited")
		}},
	})
}

func writesMessage(c *copiesCase) {
	c.t.Helper()
	movesMessage(c, map[string]any{})
}

func writesMessageToS(c *copiesCase) {
	c.t.Helper()
	c.s = c.session("S")
	movesMessage(c, map[string]any{"target": c.s.target(), "delivery": "steer"})
}

func movesMessage(c *copiesCase, input map[string]any) {
	c.t.Helper()
	c.post = c.message(input)
	c.idle()
	c.copiesRig.moved = append(c.copiesRig.moved, c.post)
}

func roleWithALateHolder(c *copiesCase) (role string, s *copiesSession, steer *sendRule, text string) {
	c.t.Helper()
	role = c.routeRole("R")
	c.routes(role)
	s = c.session("S")
	return role, s, c.sending(s.target(), "steer", 1, sendHeld), c.newText()
}

func editThatMentions(c *copiesCase, s *copiesSession, steer *sendRule) {
	c.t.Helper()
	editTextThatMentions(c, s, steer, c.newText())
}

func editTextThatMentions(c *copiesCase, s *copiesSession, steer *sendRule, text string) {
	c.t.Helper()
	c.editTo(c.post, text+mentionLinks([]string{s.target()}))
	c.tried(steer, c.post)
	c.expire(c.post, s.target(), 1, "steer")
}

type copyWay func(c *copiesCase, s *copiesSession, role, text string, edit func())

func lateHolder(c *copiesCase, way copyWay) {
	c.t.Helper()
	role, s, steer, text := roleWithALateHolder(c)
	way(c, s, role, text, func() { editTextThatMentions(c, s, steer, text) })
	s.sees("copy edited [steer@S#1]")
	steer.landHeld(c.t)
	s.expectOn("the steer after the role's copy", []string{"steer@S#1 v1"}, nil)
}

func claimsOnceKept(c *copiesCase, s *copiesSession, role, _ string, edit func()) {
	c.t.Helper()
	edit()
	c.idle()
	s.takes(role)
}

func handedOverByDispatch(c *copiesCase, s *copiesSession, role, text string, edit func()) {
	c.t.Helper()
	lane, own := c.copiesRig.holdCopies(c.t, bus.KeptRoleSubject(role), text), c.holdCopiesTo(s, text)
	edit()
	kept := lane.next()
	s.takes(role)
	if shown := s.shown(); len(shown) != 0 {
		c.t.Errorf("S is shown %q before the copy is kept, want nothing", shown)
	}
	c.awaitLaneWalked(role)
	lane.store(kept, kept.Data)
	handed := own.next()
	if got, want := envelopePayload(c.t, handed), envelopePayload(c.t, kept); got != want {
		c.t.Errorf("Dispatch hands over %s, want the copy that it kept, %s", got, want)
	}
	own.store(handed, handed.Data)
}

func takenFromAnUnreadHolder(c *copiesCase, s *copiesSession, role, text string, edit func()) {
	c.t.Helper()
	unreadHolder(c, role, text, edit)
	s.takes(role)
}

func handedOverFromAGoneHolder(c *copiesCase, s *copiesSession, role, text string, edit func()) {
	c.t.Helper()
	h := unreadHolder(c, role, text, edit)
	s.owed = append(s.owed, c.tellTail(h))
	h.deregisters()
	s.claimsRole(role, h)
}

func unreadHolder(c *copiesCase, role, text string, edit func()) *copiesSession {
	c.t.Helper()
	h := c.session("H")
	h.takes(role)
	h.expect("the role has no message")
	h.stop()
	edit()
	c.idle()
	c.awaitStored(contracts.LegacyAgentSubject(h.id), text)
	return h
}

func (c *copiesCase) awaitLaneWalked(role string) {
	c.t.Helper()
	testwait.Until(c.t, "the listener to have walked the lane of "+c.names["role:"+role], func() (bus.KeptRoleCursor, bool) {
		var cursor bus.KeptRoleCursor
		last, err := c.js.GetLastMsg(bus.Stream, bus.KeptRoleSubject(role))
		if err != nil {
			return cursor, false
		}
		stored, err := c.js.GetLastMsg(bus.Stream, bus.KeptRoleCursorSubject(role))
		if err != nil {
			return cursor, false
		}
		c.decode("a lane's cursor", stored.Data, &cursor)
		return cursor, cursor.Kept >= last.Sequence && cursor.Claiming == 0
	})
}

func replyToALateHolder(c *copiesCase, copied string, others ...string) {
	c.t.Helper()
	role, s, steer, _ := roleWithALateHolder(c)
	reply := c.release1Reply("steer", append([]string{s.target()}, others...)...)
	c.tried(steer, reply)
	for _, other := range others {
		c.attemptReads(reply, other, 1, "sent steer")
	}
	c.expire(reply, s.target(), 1, "steer")
	c.idle()
	s.takes(role)
	s.sees(copied)
	steer.landHeld(c.t)
	s.expectOn("the steer after the role's copy", []string{"steer@S#1"}, nil)
}

func twoEditsThatMention(c *copiesCase, edit func(target string)) {
	c.t.Helper()
	role := c.issueRole("Y")
	s := c.session("S")
	s.takes(role)
	edit(s.target())
	c.attemptReads(c.post, s.target(), 1, "sent steer")
	s.expect("the first edit", "steer@S#1 v1")
	edit("role:" + role)
	c.attemptReads(c.post, "role:"+role, 1, "sent steer")
	s.expect("the second edit", "steer@Y#1 v2")
}

func editIsNotAdopted(c *copiesCase) {
	c.t.Helper()
	c.s.expect("the message from before the migration", "unmarked steer@S#1")
	u, marker := c.session("T"), c.session("X")
	steer := c.sending(u.target(), "steer", 1, sendUnavailable)
	c.edit(c.post, u.target())
	c.tried(steer, c.post)
	c.lapse(c.post, u.target(), 1)
	if lapsed := readCopiesRow[bool](c.t, c.copiesRig, "the message side of a lapsed attempt", `
		select claimed_at < now() - interval '1 hour' and created_at < now() - interval '1 hour'
		from message_deliveries where message_id = $1 and comment_target = $2 and comment_attempt = 1
	`, c.post, u.target()); !lapsed {
		c.t.Fatal("the attempt has lapsed on the comment's side alone, so release 1's mirror is not in place")
	}
	owed := c.sending(marker.target(), "steer", 1, sendUnavailable)
	other := c.comment("steer", marker.target())
	c.tried(owed, other)
	c.lapse(other, marker.target(), 1)
	c.exec(c.t, "leave an attempt with no intent", `delete from delivery_intents where post_id = $1`, other)
	owed.becomes(sendTaken)
	c.wakeIntents()
	marker.sees("steer@X#1")
	if written := readCopiesRow[int](c.t, c.copiesRig, "the message intents of an adoption", `
		select count(*) from delivery_intents where post_id = $1 and post_kind = 'message' and state = 'pending'
	`, c.post); written != 0 {
		c.t.Errorf("the adoption wrote %d message intents of the edited post, want none", written)
	}
	steer.becomes(sendTaken)
	c.due(c.post)
	c.due(other)
	c.attemptReads(c.post, u.target(), 1, "sent steer")
	u.expect("the edit once", "steer@T#1 v1")
	c.s.expect("nothing more of the message")
}

func retryWithTwoNumbers(c *copiesCase) {
	c.t.Helper()
	s, u := c.session("S"), c.session("T")
	reply := c.release1Reply("steer", u.target(), s.target())
	c.attemptReads(reply, u.target(), 1, "sent steer")
	c.attemptReads(reply, s.target(), 1, "sent steer")
	c.idle()
	c.unmentions(reply, u.target())
	s.expect("the reply's steer", "steer@S#1")
	c.requireErrorOf(s, reply, 1)
	again := c.sending(s.target(), "steer", 2, sendLost, sendUnavailable)
	if number := c.messageRetry(reply, "steer"); number != 3 {
		c.t.Errorf("the Retry has the number %d on the message, want 3", number)
	}
	c.tried(again, reply)
	c.exec(c.t, "leave the next try to release 1", `
		update delivery_intents set next_attempt_at = now() + interval '1 hour' where post_id = $1 and state = 'pending'
	`, reply)
	if !c.release1NextTry(reply, s.target(), 2) {
		c.t.Error("the stream stored release 1's next try of the attempt, want it dropped as a duplicate")
	}
	again.becomes(sendTaken)
	c.due(reply)
	c.attemptReads(reply, s.target(), 2, "sent steer duplicate")
	s.expect("the Retry once", "steer@S#2 retry n2")
}

func (c *copiesCase) requireError(s *copiesSession, post string) {
	c.t.Helper()
	c.requireErrorOf(s, post, 1)
}

func (c *copiesCase) requireErrorOf(s *copiesSession, post string, attempt int) {
	c.t.Helper()
	if answer := c.answers(s, post, s.target(), attempt, map[string]any{"error": "I cannot say."}); answer.status != http.StatusOK {
		c.t.Fatalf("%s's error on attempt %d: %s, want 200", s.label, attempt, answer)
	}
}

type postWriter func(c *copiesCase, s *copiesSession, text string) string

func writtenComment(c *copiesCase, s *copiesSession, text string) string {
	c.t.Helper()
	return c.commentWith(map[string]any{"body": text}, "steer", s.target())
}

func writtenReply(c *copiesCase, s *copiesSession, text string) string {
	c.t.Helper()
	return c.commentWith(map[string]any{"body": text, "reply_to": c.post}, "steer", s.target())
}

func writtenByRelease1(c *copiesCase, s *copiesSession, text string) string {
	c.t.Helper()
	return c.release1Writes(release1Post{body: text, mode: "steer", targets: []string{s.target()}, asked: true})
}

func topicFirst(c *copiesCase, write postWriter) {
	c.t.Helper()
	s := c.session("S", c.topic())
	steer := c.sending(s.target(), "steer", 1, sendUnavailable)
	post := write(c, s, c.newText())
	c.tried(steer, post)
	s.sees("topic created")
	steer.becomes(sendTaken)
	c.due(post)
	c.attemptReads(post, s.target(), 1, "sent steer")
	s.expectOn("the steer after the topic's frame", []string{"steer@S#1"}, nil)
}

func steerFirst(c *copiesCase, write postWriter) {
	c.t.Helper()
	s, text := c.session("S", c.topic()), c.newText()
	topic := c.copiesRig.holdCopies(c.t, c.topicSubject("comment.created"), text)
	post := write(c, s, text)
	created := topic.keep()
	c.attemptReads(post, s.target(), 1, "sent steer")
	s.sees("steer@S#1")
	topic.land(created)
	s.expectOn("the topic's frame after the steer", []string{"topic created"}, nil)
}

func targetedMessage(c *copiesCase) {
	c.t.Helper()
	s := c.session("S", c.topic())
	post := c.message(map[string]any{"target": s.target(), "delivery": "steer"})
	subject := contracts.LegacyAgentSubject(s.id)
	c.awaitStored(subject, post)
	stored, err := c.js.GetLastMsg(bus.Stream, subject)
	if err != nil {
		c.t.Fatalf("read the message's stored frame: %v", err)
	}
	var item contracts.Envelope
	c.decode("the message's stored frame", stored.Data, &item)
	if want := contracts.AgentSendDedupeKey(s.id, model.MessageIdempotencyKey(post, "steer")); item.DedupeKey != want {
		c.t.Errorf("the message's frame has the key %q, want main's %q", item.DedupeKey, want)
	}
	if item.EventID == "" || strings.HasPrefix(item.EventID, contracts.DispatchCommentEventIDPrefix) || strings.HasPrefix(item.EventID, "dispatch-") {
		c.t.Errorf("the message's frame has the event id %q, want one that the listener made, as at main", item.EventID)
	}
	if s.recorded {
		s.expectAll("the message and the topic's frame of it", "topic message.created", "unmarked steer@S#1")
		return
	}
	s.expect("the message once", "unmarked steer@S#1")
}

func btwBeforeTheTopic(c *copiesCase) (s *copiesSession, post string, land func()) {
	c.t.Helper()
	text := c.newText()
	s = c.session("S", c.topic())
	topic := c.copiesRig.holdCopies(c.t, c.topicSubject("comment.created"), text)
	post = c.commentWith(map[string]any{"body": text}, "btw", s.target())
	created := topic.keep()
	c.attemptReads(post, s.target(), 1, "sent btw")
	s.sees("btw@S#1")
	return s, post, func() { topic.land(created) }
}

func copyWithNoList(c *copiesCase) (role string, s *copiesSession, steer *sendRule) {
	c.t.Helper()
	role, s, steer, text := roleWithALateHolder(c)
	lane := c.copiesRig.holdCopies(c.t, bus.KeptRoleSubject(role), text)
	editTextThatMentions(c, s, steer, text)
	kept := lane.next()
	lane.store(kept, c.withoutSends(kept.Data))
	c.idle()
	return role, s, steer
}

func (c *copiesCase) withoutSends(data []byte) []byte {
	c.t.Helper()
	var item map[string]json.RawMessage
	c.decode("a held copy", data, &item)
	var text string
	c.decode("a held copy's payload", item["payload"], &text)
	var payload map[string]json.RawMessage
	c.decode("a held copy's event", []byte(text), &payload)
	if _, listed := payload["comment_sends"]; !listed {
		c.t.Errorf("the base's own copy names no sends: %s", text)
	}
	delete(payload, "comment_sends")
	item["payload"] = json.RawMessage(jsonBody(c.t, jsonBody(c.t, payload)))
	return []byte(jsonBody(c.t, item))
}
