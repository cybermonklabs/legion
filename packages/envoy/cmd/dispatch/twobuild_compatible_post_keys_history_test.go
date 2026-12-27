//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const (
	keysCommentRoute = "comments"
	keysMessageRoute = "messages"
)

type keysPostRead struct {
	Body       string  `json:"body"`
	DeletedAt  *string `json:"deleted_at"`
	Deliveries []struct {
		copiesAttempt
		ErrorSessionID *string `json:"error_session_id"`
	} `json:"deliveries"`
}

func readKeysPost(c *copiesCase, route, post string, cut *asof.Cut) (read keysPostRead, answer string) {
	c.t.Helper()
	path := "/api/v1/" + route + "/" + post
	if cut != nil {
		path = atTheCut(c.t, path, *cut)
	}
	var thread struct {
		Comment keysPostRead `json:"comment"`
		Message keysPostRead `json:"message"`
	}
	body := c.dispatch.call(c.t, http.MethodGet, path, "", http.StatusOK)
	c.decode("a post", body, &thread)
	if route == keysCommentRoute {
		return thread.Comment, string(body)
	}
	return thread.Message, string(body)
}

func readKeysHistory(c *copiesCase, route, post string, cut asof.Cut) (bodies []string, answer string) {
	c.t.Helper()
	var history struct {
		Entries []struct {
			Body string `json:"body"`
		} `json:"entries"`
	}
	body := c.dispatch.call(c.t, http.MethodGet, atTheCut(c.t, "/api/v1/"+route+"/"+post+"/history", cut), "", http.StatusOK)
	c.decode("a post's history", body, &history)
	for _, entry := range history.Entries {
		bodies = append(bodies, entry.Body)
	}
	return bodies, string(body)
}

type keysStage struct {
	name     string
	at       asof.Cut
	body     string
	replaced []string
	attempts []string
}

func (c *keysCase) attemptsRead(read keysPostRead) []string {
	attempts := make([]string, len(read.Deliveries))
	for index, attempt := range read.Deliveries {
		attempts[index] = fmt.Sprintf("#%d no receipt", attempt.Attempt)
		if attempt.State != "" {
			attempts[index] = fmt.Sprintf("#%d %s to %s", attempt.Attempt, attempt.copiesAttempt, c.sessionNamed(attempt.SessionID))
		}
	}
	return attempts
}

func (c *keysCase) eachReader(read func(name, route string, through *copiesCase)) {
	for _, route := range []string{keysMessageRoute, keysCommentRoute} {
		read("the process that wrote it, "+route, route, c.copiesCase)
		read("the other process, "+route, route, c.other())
	}
}

func (c *keysCase) requireStages(post string, stages []keysStage) {
	c.t.Helper()
	c.eachReader(func(reader, route string, through *copiesCase) {
		for _, stage := range stages {
			read, _ := readKeysPost(through, route, post, &stage.at)
			replaced, _ := readKeysHistory(through, route, post, stage.at)
			if attempts := c.attemptsRead(read); read.Body != stage.body || !slices.Equal(replaced, stage.replaced) || !slices.Equal(attempts, stage.attempts) {
				c.t.Errorf("%s, %s: the post reads body %q, replaced %q, attempts %q, want body %q, replaced %q, attempts %q",
					reader, stage.name, read.Body, replaced, attempts, stage.body, stage.replaced, stage.attempts)
			}
		}
	})
}

func (c *keysCase) requireNoText(post string, stages []keysStage, texts ...string) {
	c.t.Helper()
	c.eachReader(func(reader, route string, through *copiesCase) {
		for _, stage := range stages {
			read, thread := readKeysPost(through, route, post, &stage.at)
			replaced, history := readKeysHistory(through, route, post, stage.at)
			if read.DeletedAt == nil || len(replaced) != len(stage.replaced) || !slices.Equal(c.attemptsRead(read), stage.attempts) {
				c.t.Errorf("%s, %s, once deleted: the post reads deleted %t, %d replaced, attempts %q, want deleted, %d replaced, attempts %q",
					reader, stage.name, read.DeletedAt != nil, len(replaced), c.attemptsRead(read), len(stage.replaced), stage.attempts)
			}
			for _, text := range texts {
				if strings.Contains(thread, text) || strings.Contains(history, text) {
					c.t.Errorf("%s, %s: the deleted post still shows %q", reader, stage.name, text)
				}
			}
		}
	})
}

func (c *keysCase) requireReceipts(post, want string) {
	c.t.Helper()
	if got := readCopiesRow[string](c.t, c.copiesRig, "a post's receipts", `
		select coalesce(string_agg(type, ' ' order by id), 'none') from events
		where type in ('comment.delivery', 'message.delivery') and coalesce(payload ->> 'comment_id', payload ->> 'message_id') = $1
	`, post); got != want {
		c.t.Fatalf("the post has the receipts %s, want %s", got, want)
	}
}

func readsAnUnmigratedDatabase(c *keysCase) {
	c.t.Helper()
	c.requireMapping(c.t, mappingAbsent)
	s := c.session("S")
	message := c.message(map[string]any{"target": s.target(), "delivery": "btw"})
	messageAttemptSettles(c.copiesCase, message, 1, "sent btw")
	comment := c.comment("btw", s.target())
	attemptSettles(c.copiesCase, comment, s.target(), 1, "sent btw")
	c.idle()
	before := c.moment()
	requireNumber(c.copiesCase, "the message's Retry", c.other().messageRetry(message, "steer"), 2)
	messageAttemptSettles(c.other(), message, 2, "sent steer")
	requireNumber(c.copiesCase, "the comment's Retry", c.other().retry(comment, s.target(), "steer"), 2)
	attemptSettles(c.other(), comment, s.target(), 2, "sent steer duplicate")
	for _, through := range []*copiesCase{c.copiesCase, c.other()} {
		for route, post := range map[string]string{keysMessageRoute: message, keysCommentRoute: comment} {
			read, _ := readKeysPost(through, route, post, &before)
			if attempts := c.attemptsRead(read); !slices.Equal(attempts, []string{"#1 sent btw to S"}) {
				c.t.Errorf("before its Retry the post on %s reads the attempts %q, want the first alone", route, attempts)
			}
			if replaced, _ := readKeysHistory(through, route, post, before); len(replaced) != 0 {
				c.t.Errorf("before its Retry the post on %s has the replaced texts %q, want none", route, replaced)
			}
		}
	}
	c.requireMapping(c.t, mappingAbsent)
}

func readsAMirroredReply(c *keysCase) {
	c.t.Helper()
	s, first, second := c.session("S"), c.newText(), c.newText()
	reply := c.release1Writes(release1Post{body: first, parent: c.post, mode: "btw", targets: []string{s.target()}, failed: true})
	c.idle()
	c.requireReceipts(reply, "none")
	stages := []keysStage{{name: "before the Retry", at: c.moment(), body: first, attempts: []string{"#1 no receipt"}}}

	requireNumber(c.copiesCase, "the message Retry", c.other().messageRetry(reply, "steer"), 2)
	attemptSettles(c.copiesCase, reply, s.target(), 2, "sent steer")
	c.idle()
	c.requireReceipts(reply, "message.delivery")
	s.expect("the Retry", "steer@S#2 retry")
	retried := []string{"#1 no receipt", "#2 sent steer to S"}
	stages = append(stages, keysStage{name: "after the Retry", at: c.moment(), body: first, attempts: retried})

	c.person(http.MethodPatch, "/api/v1/messages/"+reply, map[string]any{"body": second}, http.StatusOK)
	c.idle()
	stages = append(stages, keysStage{name: "after the edit", at: c.moment(), body: second, replaced: []string{first}, attempts: retried})
	c.requireStages(reply, stages)

	c.person(http.MethodDelete, "/api/v1/messages/"+reply, map[string]any{}, http.StatusOK)
	c.requireNoText(reply, stages, first, second)
}

func readsAQueuedOriginal(c *keysCase) {
	c.t.Helper()
	c.requireForm("once moved", c.post, "message")
	messageAttemptSettles(c.copiesCase, c.post, 1, "queued btw")
	c.requireReceipts(c.post, "message.delivery")
	original, _ := readKeysPost(c.copiesCase, keysMessageRoute, c.post, nil)
	stages := []keysStage{{name: "before the Retry", at: c.moment(), body: original.Body, attempts: []string{"#1 queued btw to S"}}}

	c.s.start()
	c.s.sees("unmarked btw@S#1")
	requireNumber(c.copiesCase, "the same-mode Retry", c.other().messageRetry(c.post, "btw"), 2)
	if again := messageAttemptSettles(c.other(), c.post, 2, "sent btw duplicate"); again.Error != nil {
		c.t.Errorf("the Retry of a message that S has read has the error %q, want none", *again.Error)
	}
	c.requireSends("the queued send and its Retry", c.post, messageSend(c.post, 1, "btw"), messageSend(c.post, 2, "btw"))
	c.s.expect("nothing again")
	messageAttemptSettles(c.other(), c.post, 1, "queued btw")
	stages = append(stages, keysStage{name: "after the Retry", at: c.moment(), body: original.Body, attempts: []string{
		"#1 queued btw to S", "#2 sent btw duplicate to S",
	}})
	c.requireStages(c.post, stages)

	if answer := c.other().answers(c.s, c.post, c.s.target(), 1, map[string]any{"body": "I read it."}); answer.status != http.StatusCreated {
		c.t.Fatalf("the answer to the queued original: %s, want 201", answer)
	}
	attemptSettles(c.copiesCase, c.post, c.s.target(), 1, "sent btw answered")
	c.requireStages(c.post, stages)
}

func TestPostKeysHistory(t *testing.T) {
	t.Parallel()
	pair := startKeysPair(t)
	unmigrated := pair.prepareKeysRows(t, []keysRow{
		{name: "BK1/a database that release 1 has not migrated", run: func(c *keysCase) {
			writesTakenComment(c)
			repeatsTheMentionKey(c, "")
		}},
		{name: "BK7", run: readsAnUnmigratedDatabase},
	}, pair.ways()...)
	t.Run("unmigrated", func(t *testing.T) { runKeysCases(t, unmigrated) })

	runs := pair.prepareKeysRows(t, []keysRow{
		{name: "BK6/a mirrored reply", before: movesTargetlessMessage, run: readsAMirroredReply},
		{name: "BK6/Q", before: func(c *keysCase) {
			c.s = c.session("S")
			c.s.stop()
			movesMessage(c.copiesCase, map[string]any{"target": c.s.target(), "delivery": "btw"})
			messageAttemptSettles(c.copiesCase, c.post, 1, "queued btw")
		}, run: readsAQueuedOriginal},
	}, pair.ways()...)
	pair.activate(t)
	runKeysCases(t, runs)
}

func (c *keysCase) postCount() int {
	c.t.Helper()
	return readCopiesRow[int](c.t, c.copiesRig, "the issue's posts", `
		select (select count(*) from comments where issue_key = $1) + (select count(*) from messages where issue_key = $1)
	`, c.issue)
}

func answersAFailedAttempt(c *keysCase, replaced bool) {
	c.t.Helper()
	named := c.session("S0")
	reply := c.failedRelease1Reply("steer", named.target())
	if read, found := c.attempt(reply, named.target(), 1); !found || read.String() != "failed steer" || read.SessionID != nil {
		c.t.Fatalf("the attempt reads %q with the session %s (found %t), want it failed with no session and no answer", read, c.sessionNamed(read.SessionID), found)
	}
	by := named
	if replaced {
		named.stop()
		by = c.session("S")
		by.takesFrom(c.issueRole("Z"), named)
	}
	third := c.session("X")

	before, posts := c.attemptRows(reply, named.target(), 1), c.postCount()
	refused := c.other().answers(third, reply, named.target(), 1, map[string]any{"body": "Not mine."})
	if refused.status != http.StatusForbidden || refused.code() != "REPLY_FORBIDDEN" {
		c.t.Errorf("a third session's answer: %s, want 403 REPLY_FORBIDDEN", refused)
	}
	c.requireSameRows("a third session's answer", before, c.attemptRows(reply, named.target(), 1))
	if got := c.postCount(); got != posts {
		c.t.Errorf("a third session's answer turns %d posts into %d, want none stored", posts, got)
	}

	answered := c.other().answers(by, reply, named.target(), 1, map[string]any{"body": "I took it."})
	if answered.status != http.StatusCreated {
		c.t.Fatalf("%s's answer: %s, want 201", by.label, answered)
	}
	first := c.createdPost(answered.body)
	read := attemptSettles(c.copiesCase, reply, named.target(), 1, "sent steer answered")
	if session := c.sessionNamed(read.SessionID); session != by.label || read.ReplyID == nil || *read.ReplyID != first {
		c.t.Errorf("the answered attempt names the session %s, want %s and the reply %s", session, by.label, first)
	}

	before, posts = c.attemptRows(reply, named.target(), 1), c.postCount()
	again := c.answers(by, reply, named.target(), 1, map[string]any{"body": "I took it twice."})
	if again.status != http.StatusOK || c.createdPost(again.body) != first {
		c.t.Errorf("a second answer: %s, want 200 and the first answer %s", again, first)
	}
	c.requireSameRows("a second answer", before, c.attemptRows(reply, named.target(), 1))
	if got := c.postCount(); got != posts {
		c.t.Errorf("a second answer turns %d posts into %d, want none stored", posts, got)
	}
}

func (c *keysCase) requireErrorSession(when, post string, cut *asof.Cut, want string) {
	c.t.Helper()
	c.eachReader(func(reader, route string, through *copiesCase) {
		read, _ := readKeysPost(through, route, post, cut)
		if len(read.Deliveries) != 1 {
			c.t.Fatalf("%s: the post has %d attempts, want one", reader, len(read.Deliveries))
		}
		if got := c.sessionNamed(read.Deliveries[0].ErrorSessionID); got != want {
			c.t.Errorf("%s, %s: the attempt names %s for a session's error, want %s", reader, when, got, want)
		}
	})
}

func answersWithAnError(c *keysCase, recorded bool) {
	c.t.Helper()
	s := c.session("S")
	acts, reads := []sendAct{sendLost, sendUnavailable}, "pending steer"
	if recorded {
		acts, reads = []sendAct{sendRefused}, "failed steer"
	}
	send := c.sending(s.target(), "steer", 1, acts...)
	reply := c.commentWith(map[string]any{"body": c.newText(), "reply_to": c.post}, "steer", s.target())
	if recorded {
		attemptSettles(c.copiesCase, reply, s.target(), 1, reads)
	} else {
		c.tried(send, reply)
		s.sees("steer@S#1")
	}
	if read, found := c.attempt(reply, s.target(), 1); !found || read.String() != reads {
		c.t.Fatalf("before S's error the attempt reads %q (found %t), want %q", read, found, reads)
	}
	before := c.moment()
	c.requireErrorSession("before S's error", reply, nil, "nobody")
	if answer := c.other().answers(s, reply, s.target(), 1, map[string]any{"error": "I cannot take it."}); answer.status != http.StatusOK {
		c.t.Fatalf("S's error: %s, want 200", answer)
	}
	attemptSettles(c.copiesCase, reply, s.target(), 1, "failed steer")
	c.requireErrorSession("after S's error", reply, nil, "S")
	c.due(reply)
	c.idle()
	c.requireErrorSession("after the relay's next turn", reply, nil, "S")
	c.requireErrorSession("as of a time before S's error", reply, &before, "nobody")
}

func TestPostKeysAnswers(t *testing.T) {
	runKeysRows(t, []keysRow{
		{name: "BK9/the session that it mentions", before: movesTargetlessMessage, run: func(c *keysCase) { answersAFailedAttempt(c, false) }},
		{name: "BK9/the session that replaced it", before: movesTargetlessMessage, run: func(c *keysCase) { answersAFailedAttempt(c, true) }},
		{name: "BK10/after the attempt failed", before: movesTargetlessMessage, run: func(c *keysCase) { answersWithAnError(c, true) }},
		{name: "BK10/before Dispatch recorded its send", before: movesTargetlessMessage, run: func(c *keysCase) { answersWithAnError(c, false) }},
	})
}
