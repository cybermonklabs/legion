//go:build twobuild

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (c *keysCase) hold(what string, lock func(ctx context.Context, tx pgx.Tx) error) (held pgx.Tx, release func()) {
	c.t.Helper()
	ctx := testwait.Context(c.t)
	held, err := c.database.Pool.Begin(ctx)
	if err != nil {
		c.t.Fatalf("begin a transaction that holds %s: %v", what, err)
	}
	release = sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
	c.t.Cleanup(release)
	if err := lock(ctx, held); err != nil {
		c.t.Fatalf("hold %s: %v", what, err)
	}
	return held, release
}

func holdingRows(statement string, args ...any) func(ctx context.Context, tx pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, statement, args...)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("took %d rows, want one", tag.RowsAffected())
		}
		return err
	}
}

func enteringAttemptWrite(ctx context.Context, tx pgx.Tx, post string) error {
	active, err := store.EnterPostAttemptWrite(ctx, tx, []string{post})
	if err == nil && !active {
		err = errors.New("the mapping is not active")
	}
	return err
}

type pressed struct {
	answer httpAnswer
	err    error
}

func pressing(c *copiesCase, path string, body map[string]any, header http.Header) <-chan pressed {
	c.t.Helper()
	process, sent, answered := c.dispatch, jsonBody(c.t, body), make(chan pressed, 1)
	go func() {
		answer, err := process.trySend(http.MethodPost, path, sent, header)
		answered <- pressed{answer, err}
	}()
	return answered
}

func pressingRetry(c *copiesCase, post, target, mode string) <-chan pressed {
	c.t.Helper()
	return pressing(c, "/api/v1/comments/"+post+"/deliveries", map[string]any{"target": target, "delivery": mode}, asUser(dispatchTestLogin))
}

func pressingAnswer(c *copiesCase, s *copiesSession, post string) <-chan pressed {
	c.t.Helper()
	return pressing(c, "/api/v1/comments/"+post+"/reply", map[string]any{
		"target": s.target(), "attempt": 1, "body": "I read it.", "actor": map[string]string{"kind": "session", "id": s.id},
	}, http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
}

func (c *keysCase) requireCreated(what string, got pressed) []byte {
	c.t.Helper()
	if got.err != nil || got.answer.status != http.StatusCreated {
		c.t.Fatalf("%s answers %s (%v), want 201", what, got.answer, got.err)
	}
	return got.answer.body
}

func (c *keysCase) requireAnswered(what string, answered <-chan pressed) []byte {
	c.t.Helper()
	return c.requireCreated(what, testwait.Receive(c.t, what+" to be answered", answered))
}

// awaitEnteredBehind waits until a server's writer is stopped at the rows that holder has, and
// requires that the writer took the arm's key before it came to them.
func (c *keysCase) awaitEnteredBehind(what string, holder pgx.Tx) {
	c.t.Helper()
	storetest.WaitForLockWaiters(c.t, holder, 1)
	var entered bool
	if err := holder.QueryRow(testwait.Context(c.t), `
		select coalesce(bool_and(exists (
			select from pg_locks arm
			where arm.pid = waiting.pid and arm.locktype = 'advisory' and arm.granted and arm.mode = 'ShareLock'
			  and arm.classid = x'41524D44'::int::oid and arm.objid = 0
		)), false)
		from pg_locks waiting where not waiting.granted and pg_backend_pid() = any(pg_blocking_pids(waiting.pid))
	`).Scan(&entered); err != nil {
		c.t.Fatalf("read the locks of %s: %v", what, err)
	}
	if !entered {
		c.t.Fatalf("%s waits for a row and does not hold the arm's key, want the key first", what)
	}
}

func TestPostKeysDrainBeforeTheArm(t *testing.T) {
	t.Parallel()
	pair := startKeysPair(t)
	retries, answers := pair.newKeysCase(t, pair.first, pair.second), pair.newKeysCase(t, pair.second, pair.first)
	for _, c := range []*keysCase{retries, answers} {
		writesTakenComment(c)
	}
	storetest.InstallRelease1Mapping(t, pair.database)
	pair.requireMapping(t, mappingInstalled)

	drained := t.Run("BK2/the arm waits for each inactive writer", func(t *testing.T) {
		retries.t, answers.t = t, t
		mention, letRetry := retries.hold("a mention's row", holdingRows(`select 1 from comment_mentions where comment_id = $1 for update`, retries.post))
		retried := pressingRetry(retries.copiesCase, retries.post, retries.s.target(), "steer")
		retries.awaitEnteredBehind("a Retry", mention)
		attempt, letAnswer := answers.hold("an attempt's row", holdingRows(`select 1 from comment_deliveries where comment_id = $1 for update`, answers.post))
		answered := pressingAnswer(answers.copiesCase, answers.s, answers.post)
		answers.awaitEnteredBehind("an answer, which opens no attempt", attempt)

		armed := make(chan struct{})
		go func() {
			defer close(armed)
			storetest.ArmRelease1Mapping(t, pair.database)
		}()
		armWaits := func(behind string) {
			t.Helper()
			testwait.Until(t, "the arm to wait for "+behind, func() (bool, bool) {
				select {
				case <-armed:
					t.Fatalf("the arm ends while %s still holds its key", behind)
				default:
				}
				waits := readCopiesRow[bool](t, pair.copiesRig, "whether the arm waits", `
					select exists (
						select from pg_locks
						where locktype = 'advisory' and not granted and mode = 'ExclusiveLock' and classid = x'41524D44'::int::oid and objid = 0
						  and database = (select oid from pg_database where datname = current_database()))
				`)
				return waits, waits
			})
			pair.requireMapping(t, mappingInstalled)
		}
		// The arm reports through t, so a failure here has to see it end first, and it ends only once both
		// writers do.
		t.Cleanup(func() {
			letRetry()
			letAnswer()
			testwait.ReceiveInCleanup(t, "the arm to end", armed)
		})
		armWaits("a Retry and an answer")
		letRetry()
		retries.requireAnswered("the Retry", retried)
		armWaits("an answer")
		letAnswer()
		answers.requireAnswered("the answer", answered)
		testwait.Receive(t, "the arm to commit once each writer has ended", armed)
		pair.requireMapping(t, mappingActive)
		attemptSettles(retries.copiesCase, retries.post, retries.s.target(), 2, "sent steer duplicate")
		retries.requireAddresses("after a Retry from before the arm", retries.post, "none=S/1", "none=S/2")
		attemptSettles(answers.copiesCase, answers.post, answers.s.target(), 1, "sent btw answered")
		answers.requireAddresses("after an answer from before the arm", answers.post, "none=S/1")
	})
	if !drained {
		return
	}
	for _, one := range []struct {
		name string
		c    *keysCase
		want []string
	}{
		{"the first process", retries, []string{"1=S/3", "none=S/1", "none=S/2"}},
		{"the second process", answers, []string{"1=S/2", "none=S/1"}},
	} {
		t.Run("BK2/"+one.name+" finds the mapping with no restart", func(t *testing.T) {
			c := one.c
			c.t = t
			requireNumber(c.copiesCase, "a Retry after the arm", c.retry(c.post, c.s.target(), "aside"), len(one.want))
			c.requireAddresses("after a Retry through the reservation", c.post, one.want...)
			c.requireForm("after the Retry", c.post, "none")
			post := c.comment("btw", c.s.target())
			attemptSettles(c.copiesCase, post, c.s.target(), 1, "sent btw")
			c.requireForm("once written after the arm", post, "comment")
			c.requireAddresses("after a comment's first attempt", post, "1=S/1")
			c.requireSends("a comment written after the arm", post,
				c.underMentionKey(post, c.s.target(), "btw", c.eventKey(post, "comment.created")).first("btw"))
		})
	}
}

// racesTwoTargets has both processes open an attempt of one post at once, at two targets, behind a
// writer that has reserved the next pair and then ends with nothing committed.
func racesTwoTargets(c *keysCase) {
	c.t.Helper()
	s, u := c.session("S"), c.session("T")
	post := c.commentWith(map[string]any{"body": c.newText(), "reply_to": c.post}, "steer", s.target(), u.target())
	for _, target := range []string{s.target(), u.target()} {
		attemptSettles(c.copiesCase, post, target, 1, "sent steer")
	}
	c.requireAddresses("before the race", post, "1=S/1", "2=T/1")
	c.idle()
	for round, mode := range []string{"aside", "btw"} {
		targets := []string{s.target(), u.target()}
		if round == 1 {
			slices.Reverse(targets)
		}
		held := c.addressesOf(post)
		aborted, abort := c.hold("an allocation", func(ctx context.Context, tx pgx.Tx) error {
			if err := enteringAttemptWrite(ctx, tx, post); err != nil {
				return err
			}
			return holdingRows(`
				insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at)
				select $1, $2, p.comment_attempt, p.post_attempt, $3, 'pending', now() from public.reserve_post_attempt($1, $2) p
			`, post, s.target(), mode)(ctx, tx)
		})
		first, second := pressingRetry(c.copiesCase, post, targets[0], mode), pressingRetry(c.other(), post, targets[1], mode)
		storetest.WaitForLockWaiters(c.t, aborted, 2)
		abort()
		for index, answered := range []<-chan pressed{first, second} {
			what := "the " + mode + " Retry at " + c.names[targets[index]]
			requireNumber(c.copiesCase, what, c.retriedAttempt(c.requireAnswered(what, answered)), round+2)
			attemptSettles(c.copiesCase, post, targets[index], round+2, "sent "+mode)
		}
		c.idle()
		after := c.addressesOf(post)
		if len(after) != len(held)+2 || !slices.Equal(after[:len(held)], held) {
			c.t.Fatalf("the race turns the attempts %q into %q, want the same ones and two more", held, after)
		}
		var opened []string
		for index, address := range after[len(held):] {
			number, pair, _ := strings.Cut(address, "=")
			if want := fmt.Sprint(len(held) + index + 1); number != want {
				c.t.Errorf("the race opens %q, want the number %s: the aborted writer leaves none", address, want)
			}
			opened = append(opened, pair)
		}
		slices.Sort(opened)
		if want := []string{fmt.Sprintf("S/%d", round+2), fmt.Sprintf("T/%d", round+2)}; !slices.Equal(opened, want) {
			c.t.Errorf("the race opens the attempts %q, want %q", opened, want)
		}
	}
}

// leavesCreationToItsEvent holds the publish of the event that gives a post its mentions, and has
// the intent pass run twice meanwhile. The second pass starts only once the first has ended, so a
// creation that the first took has reached the listener by then.
func leavesCreationToItsEvent(c *keysCase, kind string, targets []*copiesSession, write func(text string) string) {
	c.t.Helper()
	bystander, text := c.session("X"), c.newText()
	earlier := c.comment("btw", bystander.target())
	attemptSettles(c.copiesCase, earlier, bystander.target(), 1, "sent btw")
	topic := c.copiesRig.holdCopies(c.t, c.topicSubject(kind), text)
	post := write(text)
	frame := topic.next()
	requireUnpublished := func(when string) {
		c.t.Helper()
		if !readCopiesRow[bool](c.t, c.copiesRig, "whether an event is unpublished", `
			select bool_and(published_at is null) from events where type = $2 and payload ->> 'id' = $1
		`, post, kind) {
			c.t.Fatalf("%s the post's %s is published, want it held", when, kind)
		}
	}
	requireUnpublished("before the pass")
	want := make([]string, len(targets))
	for index, target := range targets {
		want[index] = fmt.Sprintf("%d=%s/1", index+1, target.label)
	}
	c.requireAddresses("before the pass", post, want...)
	if pending := readCopiesRow[int](c.t, c.copiesRig, "the pending creation intents", `
		select count(*) from delivery_intents where post_id = $1 and post_kind = 'comment' and attempt = 1 and state = 'pending'
	`, post); pending != len(targets) {
		c.t.Fatalf("the post has %d pending creation intents, want %d", pending, len(targets))
	}
	for index, mode := range []string{"steer", "aside"} {
		requireNumber(c.copiesCase, "another comment's Retry", c.other().retry(earlier, bystander.target(), mode), index+2)
		attemptSettles(c.copiesCase, earlier, bystander.target(), index+2, "sent "+mode)
	}
	c.requireSends("while the event is unpublished", post)
	requireUnpublished("after the pass")

	topic.store(frame, frame.Data)
	var sends []keyedSend
	for _, target := range targets {
		attemptSettles(c.copiesCase, post, target.target(), 1, "sent steer")
		sends = append(sends, c.underMessageKeys(post, target.target(), c.eventKey(post, kind)).first("steer"))
	}
	c.requireSendsInAnyOrder("once the event is published", post, sends...)
}

func TestPostKeysAddresses(t *testing.T) {
	runKeysRows(t, []keysRow{
		{name: "BK3/two targets, two processes and an aborted writer", before: movesTargetlessMessage, run: racesTwoTargets},
		{name: "BK3/a resumed attempt", before: movesTargetlessMessage, run: func(c *keysCase) {
			s, u := c.session("S"), c.session("T")
			post := c.commentWith(map[string]any{"body": c.newText(), "reply_to": c.post}, "steer", s.target(), u.target())
			attemptSettles(c.copiesCase, post, s.target(), 1, "sent steer")
			attemptSettles(c.copiesCase, post, u.target(), 1, "sent steer")
			c.putOff(post, 2)
			requireNumber(c.copiesCase, "T's Retry", c.retry(post, u.target(), "aside"), 2)
			c.requireAddresses("after T's Retry", post, "1=S/1", "2=T/1", "3=T/2")
			c.lapse(post, u.target(), 2)
			requireNumber(c.copiesCase, "S's Retry beside T's lapsed attempt", c.other().retry(post, s.target(), "btw"), 2)
			opened := []string{"1=S/1", "2=T/1", "3=T/2", "4=S/2"}
			c.requireAddresses("after S's Retry", post, opened...)
			requireNumber(c.copiesCase, "T's Retry of its lapsed attempt", c.other().retry(post, u.target(), "aside"), 2)
			c.requireAddresses("after a Retry that takes the lapsed attempt", post, opened...)
			c.due(post)
			attemptSettles(c.copiesCase, post, s.target(), 2, "sent btw")
			attemptSettles(c.copiesCase, post, u.target(), 2, "sent aside")
			requireNumber(c.copiesCase, "T's next Retry", c.retry(post, u.target(), "btw"), 3)
			c.requireAddresses("after T's next Retry", post, append(opened, "5=T/3")...)
			attemptSettles(c.copiesCase, post, u.target(), 3, "sent btw")
			created := c.eventKey(post, "comment.created")
			ofS, ofT := c.underMessageKeys(post, s.target(), created), c.underMessageKeys(post, u.target(), created)
			c.requireSendsInAnyOrder("each attempt in its own mode", post,
				ofS.first("steer"), ofT.first("steer"), ofS.retry(2, "btw"), ofT.retry(2, "aside"), ofT.retry(3, "btw"))
		}},
		{name: "BK3/an original that release 1 has not copied", before: func(c *keysCase) {
			c.s = c.session("S")
			c.sending(c.s.target(), "steer", 1, sendRefused)
			c.post = c.message(map[string]any{"target": c.s.target(), "delivery": "steer"})
			messageAttemptSettles(c.copiesCase, c.post, 1, "failed steer")
			requireNumber(c.copiesCase, "the aside Retry", c.other().messageRetry(c.post, "aside"), 2)
			messageAttemptSettles(c.copiesCase, c.post, 2, "sent aside")
			c.idle()
		}, run: func(c *keysCase) {
			if copied := readCopiesRow[bool](c.t, c.copiesRig, "whether a message has a comment", `
				select exists (select from comments where id = $1)
			`, c.post); copied {
				c.t.Fatal("the message has a comment, want one that release 1 has not copied")
			}
			requireNumber(c.copiesCase, "the btw Retry", c.other().messageRetry(c.post, "btw"), 3)
			c.requireAddresses("after the Retry", c.post, "1=S/1", "2=S/2", "3=S/3")
			c.requireForm("once the Retry has carried it", c.post, "message")
			attemptSettles(c.other(), c.post, c.s.target(), 3, "sent btw")
			c.requireSends("the message's Retries", c.post,
				messageSend(c.post, 1, "steer"), messageSend(c.post, 2, "aside"), messageSend(c.post, 3, "btw"))
			c.s.expect("each Retry once", "unmarked aside@S#2", "unmarked btw@S#3")
		}},
		{name: "BK3/an answer to an attempt with no number on the post", before: writesTakenComment, run: func(c *keysCase) {
			c.requireAddresses("after the migration", c.post, "none=S/1")
			held, release := c.hold("the post's allocation key", func(ctx context.Context, tx pgx.Tx) error {
				return enteringAttemptWrite(ctx, tx, c.post)
			})
			answered := pressingAnswer(c.other(), c.s, c.post)
			c.requireCreated("the answer", testwait.Until(c.t, "the answer while another writer holds the post's allocation key", func() (pressed, bool) {
				select {
				case got := <-answered:
					return got, true
				default:
				}
				if waiting, err := storetest.LockWaiters(testwait.Context(c.t), held); err != nil || waiting > 0 {
					c.t.Fatalf("%d writers wait for the post's allocation key (%v), want an answer to need none", waiting, err)
				}
				return pressed{}, false
			}))
			release()
			attemptSettles(c.copiesCase, c.post, c.s.target(), 1, "sent btw answered")
			c.requireAddresses("after the answer", c.post, "none=S/1")
		}},
		{name: "BK4/release 1's attempt beside this build's work", before: writesTakenMessage, run: func(c *keysCase) {
			requireNumber(c.copiesCase, "release 1's Retry", c.release1RetryOf(c.post, c.s.target(), "steer"), 2)
			c.leftPending = 1
			before := c.attemptRows(c.post, c.s.target(), 2)
			if strings.Count(before, "intent: ") != 1 || !strings.Contains(before, `"post_kind": "comment"`) {
				c.t.Fatalf("release 1's attempt has the rows\n%s\nwant a comment intent alone", before)
			}
			added := c.session("T")
			c.other().edit(c.post, added.target())
			attemptSettles(c.copiesCase, c.post, added.target(), 1, "sent steer")
			later := c.comment("steer", c.s.target())
			attemptSettles(c.copiesCase, later, c.s.target(), 1, "sent steer")
			c.idle()
			c.requireSameRows("this build's work", before, c.attemptRows(c.post, c.s.target(), 2))
			c.requireSends("the message that release 1 retries", c.post, messageSend(c.post, 1, "steer"),
				c.underMessageKeys(c.post, added.target(), c.eventKey(c.post, "comment.edited")).first("steer"))
			c.s.expect("this build's sends alone", "unmarked steer@S#1", "steer@S#1")
			added.expect("the mention that the edit gives", "steer@T#1 v1")
		}},
		{name: "BK4/two targets of one session", before: movesTargetlessMessage, run: func(c *keysCase) {
			s, role := c.session("S"), c.routeRole("R")
			s.takes(role)
			byRole := "role:" + role
			reply := c.commentWith(map[string]any{"body": c.newText(), "reply_to": c.post}, "steer", s.target(), byRole)
			attemptSettles(c.copiesCase, reply, s.target(), 1, "sent steer")
			if reached := c.sessionNamed(attemptSettles(c.copiesCase, reply, byRole, 1, "sent steer").SessionID); reached != "S" {
				c.t.Fatalf("the role's attempt reaches %s, want S, the session of the other target", reached)
			}
			requireNumber(c.copiesCase, "the role's aside Retry", c.other().retry(reply, byRole, "aside"), 2)
			attemptSettles(c.copiesCase, reply, byRole, 2, "sent aside")
			c.putOff(reply, 2)
			requireNumber(c.copiesCase, "S's aside Retry", c.retry(reply, s.target(), "aside"), 2)
			requireNumber(c.copiesCase, "the role's btw Retry", c.other().retry(reply, byRole, "btw"), 3)
			attemptSettles(c.copiesCase, reply, byRole, 3, "sent btw")
			if waiting, found := c.attempt(reply, s.target(), 2); !found || waiting.String() != "pending aside" {
				c.t.Fatalf("S's own attempt reads %q (found %t) after the role's later one, want it pending", waiting, found)
			}
			c.due(reply)
			attemptSettles(c.copiesCase, reply, s.target(), 2, "sent aside")
		}},
		{name: "BK5/a reply with two mentions", before: movesTargetlessMessage, run: func(c *keysCase) {
			s, u := c.session("S"), c.session("T")
			leavesCreationToItsEvent(c, "comment.created", []*copiesSession{s, u}, func(text string) string {
				return c.commentWith(map[string]any{"body": text, "reply_to": c.post}, "steer", s.target(), u.target())
			})
			s.expect("S's own mention", "steer@S#1")
			u.expect("T's own mention", "steer@T#1")
		}},
		{name: "BK5/a mention that an edit gives", before: movesTargetlessMessage, run: func(c *keysCase) {
			s := c.session("S")
			leavesCreationToItsEvent(c, "comment.edited", []*copiesSession{s}, func(text string) string {
				c.editTo(c.post, text+mentionLinks([]string{s.target()}))
				return c.post
			})
			s.expect("the mention", "steer@S#1 v1")
		}},
	})
}
