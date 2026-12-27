//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

type copiesHosts int

const (
	onEachHost copiesHosts = iota
	onTheRecorder
	onTheOlderHost
)

func (h copiesHosts) each(run func(host string, current bool)) {
	if h != onTheOlderHost {
		run("recorder", true)
	}
	if h != onTheRecorder {
		run("older", false)
	}
}

type copiesRow struct {
	name   string
	hosts  copiesHosts
	before func(c *copiesCase)
	run    func(c *copiesCase)
}

func runCopiesRows(t *testing.T, rows []copiesRow, build ...string) {
	t.Helper()
	t.Parallel()
	rig := newCopiesRig(t, build...)
	runCopiesRowsOn(t, rig, rows)
}

func runCopiesRowsOn(t *testing.T, rig *copiesRig, rows []copiesRow) {
	t.Helper()
	type prepared struct {
		name string
		c    *copiesCase
		run  func(c *copiesCase)
	}
	var cases []prepared
	for _, row := range rows {
		row.hosts.each(func(host string, current bool) {
			name := row.name + "/" + host
			if !current && rig.older == nil {
				cases = append(cases, prepared{name: name, c: &copiesCase{}, run: func(c *copiesCase) { olderHostBuild(c.t) }})
				return
			}
			c := rig.newCase(t, current)
			if row.before != nil {
				row.before(c)
			}
			cases = append(cases, prepared{name: name, c: c, run: row.run})
		})
	}
	rig.migrate(t)
	for _, one := range cases {
		t.Run(one.name, func(t *testing.T) {
			t.Parallel()
			one.c.t = t
			one.run(one.c)
		})
	}
}

func TestFormCopiesOfASendAndItsRetry(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC01", run: func(c *copiesCase) {
			s := c.session("S")
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "sent btw")
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("btw is taken", "btw@S#1", "steer@S#2 retry")
		}},
		{name: "FC02", run: func(c *copiesCase) {
			s := c.session("S")
			c.sending(s.target(), "btw", 1, sendRefused)
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "failed btw")
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("btw is refused", "steer@S#2 retry")
		}},
		{name: "FC04", run: func(c *copiesCase) {
			s := c.session("S")
			gone := c.sending(s.target(), "btw", 1, sendGone)
			post := c.comment("btw", s.target())
			c.tried(gone, post)
			c.expire(post, s.target(), 1, "btw")
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("btw is lost and not stored", "steer@S#2 retry")
		}},
		{name: "FC05/the Retry is taken", run: func(c *copiesCase) {
			s := c.session("S")
			btw := c.sending(s.target(), "btw", 1, sendUnavailable)
			post := c.comment("btw", s.target())
			c.tried(btw, post)
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			btw.becomes(sendTaken)
			superseded := c.attemptReads(post, s.target(), 1, "failed btw")
			if superseded.Error == nil || !strings.HasPrefix(*superseded.Error, "superseded by a retry in another mode") {
				c.t.Errorf("btw's attempt says %v, want that a Retry in another mode superseded it", superseded.Error)
			}
			s.expect("btw waits for its next try", "steer@S#2 retry")
		}},
		{name: "FC05/the Retry is refused", run: func(c *copiesCase) {
			s := c.session("S")
			btw := c.sending(s.target(), "btw", 1, sendUnavailable)
			c.sending(s.target(), "steer", 2, sendRefused)
			post := c.comment("btw", s.target())
			c.tried(btw, post)
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "failed steer")
			btw.becomes(sendTaken)
			c.attemptReads(post, s.target(), 1, "sent btw")
			s.expect("steer is refused", "btw@S#1")
		}},
		{name: "FC05b/btw is not stored", run: func(c *copiesCase) {
			s := c.session("S")
			btw := c.sending(s.target(), "btw", 1, sendUnavailable)
			post := c.comment("btw", s.target())
			c.tried(btw, post)
			c.lapse(post, s.target(), 1)
			if number := c.retry(post, s.target(), "steer"); number != 2 {
				c.t.Errorf("the Retry in another mode has the number %d, want an attempt of its own, 2", number)
			}
			c.due(post)
			c.attemptReads(post, s.target(), 1, "failed btw")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("btw's claim lapses", "steer@S#2 retry")
		}},
		{name: "FC05b/btw is stored", run: func(c *copiesCase) {
			s := c.session("S")
			btw := c.sending(s.target(), "btw", 1, sendLost)
			post := c.comment("btw", s.target())
			c.tried(btw, post)
			c.lapse(post, s.target(), 1)
			c.retry(post, s.target(), "steer")
			c.due(post)
			c.attemptReads(post, s.target(), 1, "failed btw")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("btw's claim lapses with its frame stored", "btw@S#1", "steer@S#2 retry")
		}},
		{name: "FC05c", run: func(c *copiesCase) { retryOfALapsedSteer(c, false) }},
		{name: "FC05d", run: func(c *copiesCase) { retryOfALapsedSteer(c, true) }},
		{name: "FC05e", run: func(c *copiesCase) {
			role := c.issueRole("Y")
			c.sending("role:"+role, "steer", 1, sendRefused)
			post := c.comment("steer", "role:"+role)
			c.attemptReads(post, "role:"+role, 1, "failed steer")
			c.retry(post, "role:"+role, "steer")
			c.attemptReads(post, "role:"+role, 2, "queued steer")
			s := c.session("S")
			s.takes(role)
			s.expect("S takes the role with the Retry kept", "steer@Y#2 retry")
			c.edit(post)
			c.retry(post, "role:"+role, "steer")
			c.attemptReads(post, "role:"+role, 3, "sent steer")
			s.expect("the second Retry has the new text", "steer@Y#3 retry v1")
		}},
		{name: "FC11/each its own attempt", run: func(c *copiesCase) {
			role := c.issueRole("Y")
			post := c.comment("btw", "role:"+role)
			c.attemptReads(post, "role:"+role, 1, "queued btw")
			c.retry(post, "role:"+role, "steer")
			c.attemptReads(post, "role:"+role, 2, "queued steer")
			s := c.session("S")
			s.takes(role)
			s.expect("both modes are kept", "btw@Y#1", "steer@Y#2 retry")
		}},
		{name: "FC11/the Retry takes the kept attempt over", run: func(c *copiesCase) {
			role := c.issueRole("Y")
			btw := c.sending("role:"+role, "btw", 1, sendLost)
			post := c.comment("btw", "role:"+role)
			c.tried(btw, post)
			c.lapse(post, "role:"+role, 1)
			if number := c.retry(post, "role:"+role, "steer"); number != 1 {
				c.t.Errorf("the Retry of an attempt that reached no session has the number %d, want 1", number)
			}
			c.due(post)
			c.attemptReads(post, "role:"+role, 1, "queued steer")
			s := c.session("S")
			s.takes(role)
			s.expect("one attempt has both modes", "btw@Y#1", "steer@Y#1 retry")
		}},
		{name: "FC17", before: func(c *copiesCase) {
			c.s = c.session("S")
			c.post = c.comment("btw", c.s.target())
			c.attemptReads(c.post, c.s.target(), 1, "sent btw")
		}, run: func(c *copiesCase) {
			c.retry(c.post, c.s.target(), "steer")
			c.attemptReads(c.post, c.s.target(), 2, "sent steer duplicate")
			c.s.expect("a comment from before the migration", "unmarked btw@S#1")
		}},
		{name: "FC20c", run: func(c *copiesCase) {
			s := c.session("S")
			steer := c.sending(s.target(), "steer", 1, sendLost, sendUnavailable)
			post := c.comment("steer", s.target())
			c.tried(steer, post)
			c.edit(post)
			steer.becomes(sendTaken)
			c.attemptReads(post, s.target(), 1, "sent steer duplicate")
			s.expect("a try after an edit", "steer@S#1")
		}},
		{name: "FC24", run: sessionsOwnMarks},
		{name: "FC30", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.session("S")
			s.stop()
			post := c.comment("btw", s.target())
			c.attemptReads(post, s.target(), 1, "sent btw")
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.startsOnTheCurrentHost()
			s.expect("both frames waited for S", "btw@S#1", "steer@S#2 retry")
		}},
	})
}

func retryOfALapsedSteer(c *copiesCase, edited bool) {
	c.t.Helper()
	role := c.issueRole("Y")
	s := c.session("S")
	s.takes(role)
	gone := c.sending(s.target(), "steer", 1, sendGone)
	post := c.mixedModes(map[string]string{"role:" + role: "btw", s.target(): "steer"}, "role:"+role, s.target())
	c.attemptReads(post, "role:"+role, 1, "sent btw")
	c.tried(gone, post)
	c.lapse(post, s.target(), 1)
	want := "steer@S#1 retry"
	if edited {
		c.edit(post)
		want += " v1"
	}
	gone.becomes(sendTaken)
	if number := c.retry(post, s.target(), "steer"); number != 1 {
		c.t.Errorf("the Retry of a lapsed attempt in its own mode has the number %d, want 1", number)
	}
	c.due(post)
	c.attemptReads(post, s.target(), 1, "sent steer")
	s.expect("the Retry resumes S's lapsed steer", "btw@Y#1", want)
}

func sessionsOwnMarks(c *copiesCase) {
	c.t.Helper()
	s := c.session("S")
	text, named := "A session's own frame "+uuid.NewString(), uuid.NewString()
	marks := map[string]any{
		"attempt": 1, "mode": "btw", "comment_id": named, "target": s.target(), "event_key": "dispatch-1",
		"event_id": copiesTuple(c.t, contracts.DispatchCommentEventIDPrefix, named, s.target(), 1, "btw", ""),
		"retry":    true, "retry_key": copiesTuple(c.t, contracts.DispatchCommentRetryKeyPrefix, "dispatch-1", s.target(), "btw", "", 2), "retry_number": 2,
	}
	payload := jsonBody(c.t, map[string]any{"event": map[string]any{"type": "comment.created"}, "delivery": marks})
	status, answer := c.atListener(c.t, c.listener, http.MethodPost, "/v1/messages/send", map[string]any{
		"source": "agent", "source_session": copiesSenderSession, "target_session": s.id, "message": text, "payload": payload,
	})
	var sent listenerwire.SendResponse
	if err := json.Unmarshal(answer, &sent); err != nil || status != http.StatusOK {
		c.t.Fatalf("a session's own frame answered %d %s, want 200", status, answer)
	}
	stored, err := c.js.GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(s.id))
	if err != nil {
		c.t.Fatalf("read the session's stored frame: %v", err)
	}
	var item contracts.Envelope
	c.decode("the session's stored frame", stored.Data, &item)
	if item.EventID != sent.EventID || item.EventID == marks["event_id"] || item.EventID == marks["event_key"] {
		c.t.Errorf("the session's frame has the event id %q, want the listener's own, %q", item.EventID, sent.EventID)
	}
	if item.DedupeKey == marks["event_key"] || item.DedupeKey == marks["retry_key"] {
		c.t.Errorf("the session's frame has the key %q, which the session named", item.DedupeKey)
	}
	if item.Payload != payload {
		c.t.Errorf("the stored payload is %s, want the session's own %s", item.Payload, payload)
	}
	s.expect("a session's own frame", "message "+text)
}
