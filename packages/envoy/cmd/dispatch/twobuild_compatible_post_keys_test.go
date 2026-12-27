//go:build twobuild

package main

import (
	"net/http"
	"testing"
)

func writesSteeredMessage(c *keysCase) {
	c.t.Helper()
	c.s = c.session("S")
	movesMessage(c.copiesCase, map[string]any{"target": c.s.target(), "delivery": "steer"})
}

func writesRefusedMessage(c *keysCase) {
	c.t.Helper()
	c.sending(c.to("S"), "steer", 1, sendRefused)
	writesSteeredMessage(c)
	messageAttemptSettles(c.copiesCase, c.post, 1, "failed steer")
	c.s.expect("a refused message")
}

func writesTakenMessage(c *keysCase) {
	c.t.Helper()
	writesSteeredMessage(c)
	messageAttemptSettles(c.copiesCase, c.post, 1, "sent steer")
}

func writesTakenComment(c *keysCase) {
	c.t.Helper()
	c.s = c.session("S")
	c.post = c.comment("btw", c.s.target())
	attemptSettles(c.copiesCase, c.post, c.s.target(), 1, "sent btw")
	c.idle()
}

// keepsMessageKeys retries a message whose first steer stored nothing in two modes through each
// process. form is what the post records, or empty where the database has no such column.
func keepsMessageKeys(c *keysCase, form string) {
	c.t.Helper()
	want := []keyedSend{messageSend(c.post, 1, "steer")}
	for _, pass := range []struct {
		name    string
		through *copiesCase
		reads   string
	}{
		{"the other process", c.other(), ""},
		{"the process that wrote it", c.copiesCase, " duplicate"},
	} {
		for _, mode := range []string{"steer", "aside"} {
			what, number := "the "+mode+" Retry through "+pass.name, len(want)+1
			requireNumber(c.copiesCase, what, pass.through.messageRetry(c.post, mode), number)
			messageAttemptSettles(pass.through, c.post, number, "sent "+mode+pass.reads)
			want = append(want, messageSend(c.post, number, mode))
			c.requireSends(what, c.post, want...)
			if form != "" {
				c.requireForm("after "+what, c.post, form)
			}
		}
	}
	c.s.expect("each mode of the message once", "unmarked steer@S#2", "unmarked aside@S#3")
}

// repeatsTheMentionKey retries in two other modes a comment from before the forms, whose btw S has.
func repeatsTheMentionKey(c *keysCase, form string) {
	c.t.Helper()
	old := c.underMentionKey(c.post, c.s.target(), "btw", "")
	want := []keyedSend{old.first("btw")}
	for _, pass := range []struct {
		what, mode string
		through    *copiesCase
	}{
		{"the steer Retry through the other process", "steer", c.other()},
		{"the aside Retry through the process that wrote it", "aside", c.copiesCase},
	} {
		number := len(want) + 1
		requireNumber(c.copiesCase, pass.what, pass.through.retry(c.post, c.s.target(), pass.mode), number)
		attemptSettles(pass.through, c.post, c.s.target(), number, "sent "+pass.mode+" duplicate")
		want = append(want, old.retry(number, pass.mode))
		c.requireSends(pass.what, c.post, want...)
		if form != "" {
			c.requireForm("after "+pass.what, c.post, form)
		}
	}
	c.s.expect("the one send of the mention", "unmarked btw@S#1")
}

func TestPostKeysOfMessages(t *testing.T) {
	takenBefore := func(name, stored, change string) keysRow {
		return keysRow{name: name, before: func(c *keysCase) {
			writesTakenMessage(c)
			if change == "" {
				return
			}
			if changed := c.exec(c.t, "change a first attempt's intent", change, c.post); changed != 1 {
				c.t.Fatalf("changed %d intents of the message's first attempt, want one", changed)
			}
		}, run: func(c *keysCase) {
			if got := readCopiesRow[string](c.t, c.copiesRig, "a first attempt's intent", `
				select format('%s stored, %s with an event', count(*), count(event_id)) from delivery_intents where post_id = $1 and attempt = 1
			`, c.post); got != stored {
				c.t.Fatalf("the first attempt's intent is %q, want %q", got, stored)
			}
			c.requireForm("once moved", c.post, "message")
			want := []keyedSend{messageSend(c.post, 1, "steer")}
			for _, through := range []*copiesCase{c.other(), c.copiesCase} {
				number := len(want) + 1
				requireNumber(c.copiesCase, "the same-mode Retry", through.messageRetry(c.post, "steer"), number)
				attemptSettles(through, c.post, c.s.target(), number, "sent steer duplicate")
				want = append(want, messageSend(c.post, number, "steer"))
				c.requireSends("a Retry of a message that S has", c.post, want...)
				c.requireForm("after the Retry", c.post, "message")
			}
			c.s.expect("the message once", "unmarked steer@S#1")
		}}
	}
	runKeysRows(t, []keysRow{
		{name: "KF-M", before: writesRefusedMessage, run: func(c *keysCase) {
			c.requireForm("once moved", c.post, "message")
			keepsMessageKeys(c, "message")
		}},
		takenBefore("KF-M3", "1 stored, 1 with an event", ""),
		takenBefore("KF-M3/its first intent is gone", "0 stored, 0 with an event",
			`delete from delivery_intents where post_id = $1 and attempt = 1`),
		takenBefore("KF-M3/its first intent names no event", "1 stored, 0 with an event",
			`update delivery_intents set event_id = null where post_id = $1 and attempt = 1 and event_id is not null`),
		{name: "KF-M2", run: func(c *keysCase) {
			c.s = c.session("S")
			post := c.message(map[string]any{"target": c.s.target(), "delivery": "steer"})
			messageAttemptSettles(c.copiesCase, post, 1, "sent steer")
			c.requireForm("once written", post, "message")
			want := []keyedSend{messageSend(post, 1, "steer")}
			for _, through := range []*copiesCase{c.other(), c.copiesCase} {
				number := len(want) + 1
				requireNumber(c.copiesCase, "the same-mode Retry", through.messageRetry(post, "steer"), number)
				messageAttemptSettles(through, post, number, "sent steer duplicate")
				want = append(want, messageSend(post, number, "steer"))
				c.requireSends("a Retry of a message written beside release 1", post, want...)
				c.requireForm("after the Retry", post, "message")
			}
			c.s.expect("the message once", "unmarked steer@S#1")
		}},
	})
}

func TestPostKeysOfComments(t *testing.T) {
	runKeysRows(t, []keysRow{
		{name: "KF-C0", before: writesTakenComment, run: func(c *keysCase) {
			c.requireForm("after the migration", c.post, "none")
			repeatsTheMentionKey(c, "none")
		}},
		{name: "KF-C", run: func(c *keysCase) {
			s := c.session("S")
			post := c.release1Comment("btw", s.target())
			c.requireForm("once written", post, "comment")
			mention := c.underMentionKey(post, s.target(), "btw", c.eventKey(post, "comment.created"))
			attemptSettles(c.other(), post, s.target(), 1, "sent btw")
			requireNumber(c.copiesCase, "the steer Retry", c.other().retry(post, s.target(), "steer"), 2)
			attemptSettles(c.other(), post, s.target(), 2, "sent steer")
			c.requireSends("the Retry in another mode", post, mention.first("btw"), mention.retry(2, "steer"))
			c.requireForm("after the Retry", post, "comment")
			s.expect("each mode once", "btw@S#1", "steer@S#2 retry")
		}},
		{name: "KF-T", run: func(c *keysCase) {
			s, added := c.session("S"), c.session("T")
			post := c.release1Comment("btw", s.target())
			attemptSettles(c.copiesCase, post, s.target(), 1, "sent btw")
			want := []keyedSend{c.underMentionKey(post, s.target(), "btw", c.eventKey(post, "comment.created")).first("btw")}
			c.edit(post, added.target())
			attemptSettles(c.copiesCase, post, added.target(), 1, "sent steer")
			mention := c.underMentionKey(post, added.target(), "steer", c.eventKey(post, "comment.edited"))
			want = append(want, mention.first("steer"))
			c.requireSends("the mention that an edit gives", post, want...)
			requireNumber(c.copiesCase, "T's Retry", c.other().retry(post, added.target(), "btw"), 2)
			attemptSettles(c.other(), post, added.target(), 2, "sent btw")
			c.requireSends("T's Retry", post, append(want, mention.retry(2, "btw"))...)
			c.requireForm("after the edit and the Retry", post, "comment")
			added.expect("each mode once", "steer@T#1 v1", "btw@T#2 retry v1")
			s.expect("nothing of the edit", "btw@S#1")
		}},
		{name: "KF-W", run: func(c *keysCase) {
			s := c.session("S")
			post := c.createdPost(c.person(http.MethodPost, "/api/v1/artifacts/"+c.projectDocument()+"/comments", map[string]any{
				"body": c.newText(), "mentions": []map[string]string{{"target": s.target()}}, "delivery": "btw",
			}, http.StatusCreated))
			if owner := readCopiesRow[string](c.t, c.copiesRig, "a document comment's owner", `
				select case when issue_key is null and artifact_id is not null then 'a document alone' else 'another owner' end from comments where id = $1
			`, post); owner != "a document alone" {
				c.t.Fatalf("the comment has %s, want a document alone", owner)
			}
			attemptSettles(c.copiesCase, post, s.target(), 1, "sent btw")
			c.requireForm("once written", post, "comment")
			mention := c.underMentionKey(post, s.target(), "btw", c.eventKey(post, "comment.created"))
			requireNumber(c.copiesCase, "the steer Retry", c.other().retry(post, s.target(), "steer"), 2)
			attemptSettles(c.other(), post, s.target(), 2, "sent steer")
			c.requireSends("a comment on a document", post, mention.first("btw"), mention.retry(2, "steer"))
			c.requireForm("after the Retry", post, "comment")
			s.expect("each mode once", "btw@S#1", "steer@S#2 retry")
		}},
		{name: "KF-B", run: func(c *keysCase) {
			s := c.session("S")
			post := c.comment("btw", s.target())
			attemptSettles(c.copiesCase, post, s.target(), 1, "sent btw")
			c.requireForm("once written", post, "comment")
			mention := c.underMentionKey(post, s.target(), "btw", c.eventKey(post, "comment.created"))
			requireNumber(c.copiesCase, "the steer Retry", c.other().retry(post, s.target(), "steer"), 2)
			attemptSettles(c.other(), post, s.target(), 2, "sent steer")
			c.requireSends("a comment written beside release 1", post, mention.first("btw"), mention.retry(2, "steer"))
			c.requireForm("after the Retry", post, "comment")
			s.expect("each mode once", "btw@S#1", "steer@S#2 retry")
		}},
	})
}

func TestPostKeysOfMessageFormPosts(t *testing.T) {
	runKeysRows(t, []keysRow{
		{name: "KF-R", before: func(c *keysCase) { writesMessage(c.copiesCase) }, run: func(c *keysCase) {
			s := c.session("S")
			reply := c.release1Reply("btw", s.target())
			c.requireForm("once written", reply, "message")
			attemptSettles(c.copiesCase, reply, s.target(), 1, "sent btw")
			mention := c.underMessageKeys(reply, s.target(), c.eventKey(reply, "comment.created"))
			requireNumber(c.copiesCase, "the comment Retry", c.other().retry(reply, s.target(), "steer"), 2)
			attemptSettles(c.other(), reply, s.target(), 2, "sent steer")
			c.requireForm("after the comment Retry", reply, "message")
			requireNumber(c.copiesCase, "the message Retry", c.messageRetry(reply, "aside"), 3)
			attemptSettles(c.copiesCase, reply, s.target(), 3, "sent aside")
			c.requireForm("after the message Retry", reply, "message")
			c.requireSends("a reply in a moved thread", reply, mention.first("btw"), mention.retry(2, "steer"), mention.retry(3, "aside"))
			s.expect("each mode once", "btw@S#1", "steer@S#2 retry", "aside@S#3 retry")
		}},
		{name: "KF-P", run: func(c *keysCase) {
			s := c.session("S")
			post := writtenByRelease1(c.copiesCase, s, c.newText())
			c.requireForm("once written", post, "message")
			c.requireMessageTarget(post, s.target())
			attemptSettles(c.copiesCase, post, s.target(), 1, "sent steer")
			mention := c.underMessageKeys(post, s.target(), c.eventKey(post, "comment.created"))
			requireNumber(c.copiesCase, "the btw Retry", c.other().messageRetry(post, "btw"), 2)
			attemptSettles(c.other(), post, s.target(), 2, "sent btw")
			c.requireSends("a post of release 1's message route", post, mention.first("steer"), mention.retry(2, "btw"))
			c.requireForm("after the Retry", post, "message")
			s.expect("each mode once", "steer@S#1", "btw@S#2 retry")
		}},
		{name: "KF-P/a lapsed attempt with no known session", run: func(c *keysCase) {
			s := c.session("S")
			held := c.sending(s.target(), "steer", 1, sendUnavailable)
			post := writtenByRelease1(c.copiesCase, s, c.newText())
			c.tried(held, post)
			c.lapse(post, s.target(), 1)
			c.front.drop(held)
			c.exec(c.t, "leave an attempt with no known session", `
				update comment_deliveries set session_id = null where comment_id = $1 and attempt = 1
			`, post)
			if sessions := readCopiesRow[string](c.t, c.copiesRig, "the sessions of a lapsed attempt", `
				select format('%s and %s', coalesce(d.session_id, 'none'), coalesce(nullif(m.session_id, ''), 'none'))
				from comment_deliveries d join message_deliveries m on m.message_id = d.comment_id and m.attempt = d.post_attempt
				where d.comment_id = $1 and d.attempt = 1 and d.state = 'pending'
			`, post); sessions != "none and none" {
				c.t.Fatalf("the lapsed attempt's two sides know the sessions %s, want none and none", sessions)
			}
			mention := c.underMessageKeys(post, s.target(), c.eventKey(post, "comment.created"))
			requireNumber(c.copiesCase, "the aside Retry", c.other().messageRetry(post, "aside"), 1)
			if intents := readCopiesRow[[]string](c.t, c.copiesRig, "the intents of the attempt", `
				select array_agg(distinct delivery || ' under ' || dedupe_id) from delivery_intents where post_id = $1
			`, post); len(intents) != 1 || intents[0] != "aside under "+post+":aside" {
				c.t.Errorf("the attempt's intents are %q, want each aside under %s:aside", intents, post)
			}
			c.due(post)
			attemptSettles(c.other(), post, s.target(), 1, "sent aside")
			c.requireSendsAcrossTries("the Retry that takes the attempt", post, mention.first("steer"), mention.retry(1, "aside"))
			c.requireForm("after the Retry", post, "message")
			s.expect("the Retry alone", "aside@S#1 retry")
		}},
		{name: "KF-D/the comment route", run: func(c *keysCase) {
			s := c.session("S")
			post := c.release1DirectPost(s)
			c.requireForm("once written", post, "message")
			before := c.attemptRows(post, s.target(), 1)
			for _, through := range []*copiesCase{c.copiesCase, c.other()} {
				for _, act := range []struct {
					method, path string
					body         any
				}{
					{http.MethodPost, "/deliveries", map[string]any{"target": s.target(), "delivery": "btw"}},
					{http.MethodGet, "", nil},
				} {
					body := ""
					if act.body != nil {
						body = jsonBody(c.t, act.body)
					}
					answer := through.dispatch.send(c.t, act.method, "/api/v1/comments/"+post+act.path, body, asUser(dispatchTestLogin))
					if answer.status != http.StatusForbidden || answer.code() != "THREAD_FORBIDDEN" {
						c.t.Errorf("%s of a direct post's comment%s answers %s, want 403 THREAD_FORBIDDEN", act.method, act.path, answer)
					}
				}
			}
			c.requireSameRows("a refused comment route", before, c.attemptRows(post, s.target(), 1))
			c.requireAddresses("after the refusals", post, "1=S/1")
			c.requireSends("the refused Retries", post)
			c.requireForm("after the refusals", post, "message")
		}},
		{name: "KF-D/the message route", run: func(c *keysCase) {
			s := c.session("S")
			post := c.release1DirectPost(s)
			c.requireMessageTarget(post, s.target())
			requireNumber(c.copiesCase, "the btw Retry", c.other().messageRetry(post, "btw"), 2)
			messageAttemptSettles(c.other(), post, 2, "sent btw")
			c.requireSends("a direct post", post, messageSend(post, 2, "btw"))
			c.requireForm("after the Retry", post, "message")
			s.expect("the Retry, which has no mark", "unmarked btw@S#2")
		}},
	})
}

func TestPostKeysBesideTheBuildBeforeTheBase(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOf(t, openPinnedBuild(t, compatibleBasePredecessorVariable, compatibleBasePredecessor,
		"compatible-base predecessor", "compatibleBasePredecessor"))
	dispatchSlots.reserve(t, 3)
	rig := copiesServersOn(t, builds.database, builds.nats)
	rig.letsACasePutOffASend(t)
	earlier := func() *dispatchProcess {
		env := rig.dispatchEnv(t)
		delete(env, "DISPATCH_LISTENER_ACCOUNTS")
		return builds.startPrevious(t, env)
	}
	before := earlier()
	before.WaitForOutput(t, copiesTookHold)
	base := builds.startCurrent(t, rig.dispatchEnv(t))
	rig.serves(base)
	rig.requireMapping(t, mappingAbsent)

	rows := []keysRow{
		{name: "KF-M", run: func(c *keysCase) {
			writesRefusedMessage(c)
			messageAttemptSettles(c.other(), c.post, 1, "failed steer")
			keepsMessageKeys(c, "")
		}},
		{name: "KF-C0", run: func(c *keysCase) {
			writesTakenComment(c)
			attemptSettles(c.other(), c.post, c.s.target(), 1, "sent btw")
			repeatsTheMentionKey(c, "")
		}},
	}
	later := map[string]func(c *keysCase){
		"KF-M": func(c *keysCase) {
			c.requireForm("once moved", c.post, "message")
			want := append(c.sendsOf(c.post), messageSend(c.post, 6, "steer"))
			requireNumber(c.copiesCase, "the base's Retry once moved", c.messageRetry(c.post, "steer"), 6)
			attemptSettles(c.copiesCase, c.post, c.s.target(), 6, "sent steer duplicate")
			c.requireSends("the base's Retry once moved", c.post, want...)
			c.requireForm("after the Retry", c.post, "message")
			c.s.expect("nothing again")
		},
		"KF-C0": func(c *keysCase) {
			c.requireForm("after the migration", c.post, "none")
			want := append(c.sendsOf(c.post), c.underMentionKey(c.post, c.s.target(), "btw", "").retry(4, "steer"))
			requireNumber(c.copiesCase, "the base's Retry after the migration", c.retry(c.post, c.s.target(), "steer"), 4)
			attemptSettles(c.copiesCase, c.post, c.s.target(), 4, "sent steer duplicate")
			c.requireSends("the base's Retry after the migration", c.post, want...)
			c.requireForm("after the Retry", c.post, "none")
			c.s.expect("nothing again")
		},
	}
	var after []keysRun
	unmigrated := func(relay string) {
		t.Run("relayed by "+relay, func(group *testing.T) {
			for _, row := range rows {
				runs := rig.prepareKeysRows(group, []keysRow{row}, keysWay{"the build before writes", before, base}, keysWay{"the base writes", base, before})
				for _, run := range runs {
					run.c.keeper = t
					after = append(after, keysRun{name: run.name + ", relayed by " + relay, c: run.c, run: later[row.name]})
				}
				runKeysCases(group, runs)
			}
		})
	}
	unmigrated("the build before")
	stop(t, before)
	base.WaitForOutput(t, copiesTookHold)
	before = earlier()
	unmigrated("the base")
	if t.Failed() {
		return
	}
	stop(t, before)

	for _, run := range after {
		rig.moved = append(rig.moved, run.c.moved...)
		run.c.dispatch = base
	}
	rig.activate(t)
	runKeysCases(t, after)
}
