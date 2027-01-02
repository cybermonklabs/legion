//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	handOverHold   = "dispatch-outbox"
	handOverPasses = 6
	handOverSends  = 3

	handOverOlderSession = "roll-held-older"
)

func newHandOverRoll(t *testing.T) *deliveryRoll {
	t.Helper()
	began := time.Now()
	roll := &deliveryRoll{twoBuilds: newTwoBuilds(t), began: began, phase: began}
	roll.listener = startRollListener(t)
	dispatchSlots.reserve(t, 2)
	roll.ended(t, "schema")
	return roll
}

func (r *deliveryRoll) startEach(t *testing.T) (previous, current *dispatchProcess) {
	t.Helper()
	previous = r.startRollPrevious(t)
	current = r.startAsCurrent(t)
	r.ended(t, "start_each")
	return previous, current
}

func (r *deliveryRoll) startAsCurrent(t *testing.T) *dispatchProcess {
	t.Helper()
	current := r.startCurrent(t, r.listener.envOf(rollCurrent))
	r.tellTroublesOnFailure(t, current)
	return current
}

func (r *deliveryRoll) loadName(process *dispatchProcess) string {
	if process == r.previous() {
		return rollPrevious
	}
	return rollCurrent
}

func (r *deliveryRoll) hasTheRight(t *testing.T, process *dispatchProcess) bool {
	t.Helper()
	var token string
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select coalesce((select token from duty_holds where name = $1 and expires_at > now()), '')`,
		handOverHold).Scan(&token); err != nil {
		t.Fatalf("read who has the right to send: %v", err)
	}
	return strings.HasSuffix(token, "/"+strconv.Itoa(process.Cmd.Process.Pid))
}

func (r *deliveryRoll) awaitTheRight(t *testing.T, process *dispatchProcess) {
	t.Helper()
	untilWithin(t, rollWaitWithin, testwait.Poll, "the "+r.buildName(process)+" to have the right to send", func() (bool, bool) {
		has := r.hasTheRight(t, process)
		return has, has
	})
}

func (r *deliveryRoll) passTheRight(t *testing.T, to *dispatchProcess) {
	t.Helper()
	taken := 0
	untilWithin(t, rollWaitWithin, testwait.Poll, "the "+r.buildName(to)+" to take the right to send", func() (string, bool) {
		if r.hasTheRight(t, to) {
			return "", true
		}
		ended, err := r.database.Pool.Exec(testwait.Context(t), `with ended as (delete from duty_holds where name = $1 and token not like $2 returning name)
			select pg_notify($3, name) from ended`, handOverHold, "%/"+strconv.Itoa(to.Cmd.Process.Pid), duty.HoldReleasedChannel)
		if err != nil {
			t.Fatalf("take the right to send from its holder: %v", err)
		}
		taken += int(ended.RowsAffected())
		return fmt.Sprintf("taken %d times from the other build", taken), false
	})
}

func (r *deliveryRoll) awaitSendsOf(t *testing.T, process *dispatchProcess, count int) {
	t.Helper()
	build := r.loadName(process)
	want := r.listener.sentBy(build) + count
	untilWithin(t, rollWaitWithin, testwait.Poll, "the "+r.buildName(process)+" to send while both write", func() (int, bool) {
		sent := r.listener.sentBy(build)
		return sent, sent >= want
	})
}

func (r *deliveryRoll) requireACommentArrivesOnce(t *testing.T, writer *dispatchProcess) {
	t.Helper()
	build := r.loadName(writer)
	before := len(r.load.posts)
	r.load.mention(writer, build, "session:"+rollToldSession, rollToldSession, false)
	if len(r.load.faults) != 0 || len(r.load.posts) != before+1 {
		t.Fatalf("the %s refuses a comment that mentions a session: %v", r.buildName(writer), r.load.faults)
	}
	r.awaitSent(t)
	if stored := r.listener.storedOf(r.load.posts[before].id); len(stored) != 1 {
		t.Fatalf("the listener stored the comment of the %s as %+v, want once", r.buildName(writer), stored)
	}
}

func (r *deliveryRoll) seedMessageFromBeforeThePostsWereComments(t *testing.T, session string) {
	t.Helper()
	const person = `{"kind":"user","id":"` + dispatchTestLogin + `"}`
	ctx := testwait.Context(t)
	target := "session:" + session
	var id string
	if err := pgx.BeginFunc(ctx, r.database.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `insert into messages (author, body, target) values ($1, 'A message that nobody tried yet.', $2) returning id::text`,
			person, target).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			values ($1, 1, 'steer', $2, 'pending', $3)`, id, session, person); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id)
			values ('message', $1, $2, 1, $3, $4, 'direct', 'steer', $5)`, id, target, "agent:"+session, session, model.MessageIdempotencyKey(id, "steer"))
		return err
	}); err != nil {
		t.Fatalf("write a message of an older build that waits: %v", err)
	}
	r.load.wrote(rollPost{id: id, build: "older", target: target, recipient: session, attempts: 1, onNoIssue: true})
}

func (r *deliveryRoll) leaveSendsToTheOther(t *testing.T, killed, heir *dispatchProcess) {
	t.Helper()
	if !r.hasTheRight(t, killed) {
		r.passTheRight(t, killed)
	}
	before := len(r.load.posts)
	r.listener.holdAnswersTo(rollHeldSession, handOverOlderSession)
	r.load.mention(killed, r.loadName(killed), "session:"+rollHeldSession, rollHeldSession, false)
	r.seedMessageFromBeforeThePostsWereComments(t, handOverOlderSession)
	untilWithin(t, rollWaitWithin, testwait.Poll, "the listener to hold back the answers to both sends of the "+r.buildName(killed), func() (int, bool) {
		return len(r.listener.held), len(r.listener.held) == 2
	})
	name := r.buildName(killed)
	r.kill(t, killed)
	<-r.listener.held
	<-r.listener.held
	r.awaitTheRight(t, heir)
	r.awaitSent(t)
	posts := r.load.posts[before:]
	if len(posts) != 2 {
		t.Fatalf("setup: %d posts were written for the killed %s, want 2: %v", len(posts), name, r.load.faults)
	}
	for _, post := range posts {
		sends := r.listener.sendsOf(post.id)
		if len(sends) != 2 || sends[0].by != r.loadName(killed) || sends[1].by != r.loadName(heir) || sends[0].key != sends[1].key || sends[0].duplicate || !sends[1].duplicate {
			t.Errorf("the post %s for %s was sent as %+v, want by the %s first and then once more under the same key by the %s", post.id, post.target, sends, name, r.buildName(heir))
		}
		r.requireOneReceiptOfARepeat(t, post)
	}
}

func (r *deliveryRoll) requireOneReceiptOfARepeat(t *testing.T, post rollPost) {
	t.Helper()
	rows, err := r.database.Pool.Query(testwait.Context(t), `select payload from events where type = 'comment.delivery' and payload ->> 'comment_id' = $1`, post.id)
	if err != nil {
		t.Fatalf("read the receipts of the post for %s: %v", post.target, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil || len(payloads) != 1 {
		t.Fatalf("the post for %s has the receipts %s (%v), want one", post.target, payloads, err)
	}
	var receipt model.CommentDeliveryEventPayload
	if err := json.Unmarshal(payloads[0], &receipt); err != nil {
		t.Fatalf("decode the receipt %s: %v", payloads[0], err)
	}
	if receipt.State != model.DeliveryStateSent || !receipt.Duplicate || receipt.DeliveredAsMessage {
		t.Errorf("the receipt of the post for %s is %s, want it sent, a repeat, and not as a message: the session has the comment of the first send", post.target, payloads[0])
	}
}

func TestTwoBuildsPassTheRightToSendWhileBothWrite(t *testing.T) {
	t.Parallel()
	roll := newHandOverRoll(t)
	conn := testnats.Connect(t, roll.nats)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	previous, current := roll.startEach(t)
	deadlocks, head := rollDeadlocks(t, roll.database), streamHead(t, js)
	roll.load = newRollLoad(t, roll.listener, previous)
	began := roll.databaseNow(t)
	roll.requireACommentArrivesOnce(t, previous)
	roll.ended(t, "one_comment_of_the_previous_build")

	loaded := time.Now()
	shares := []*rollShare{roll.load.start(t, previous, rollPrevious, 2*rollOfEachSort), roll.load.start(t, current, rollCurrent, 2*rollOfEachSort)}
	holder, next := previous, current
	if roll.hasTheRight(t, current) {
		holder, next = current, previous
	}
	for range handOverPasses {
		roll.awaitSendsOf(t, holder, handOverSends)
		roll.passTheRight(t, next)
		holder, next = next, holder
	}
	roll.awaitSendsOf(t, holder, handOverSends)
	roll.ended(t, "passes")
	for _, share := range shares {
		share.finish(t)
	}
	roll.awaitSent(t)
	ended := roll.databaseNow(t)
	stop(t, next, holder)
	roll.ended(t, "both_write")

	roll.counted(t, "passes_of_the_right", handOverPasses)
	roll.requireWrites(t, loaded)
	roll.counted(t, "sends_repeated", roll.requireEachAttemptStoredOnce(t))
	roll.requireAttemptsAndQueueAlike(t)
	events := roll.events(t, began, ended)
	roll.requireEventsInStreamOnce(t, js, head, events)
	sessions := roll.requireRows(t, events, nil)
	roll.wantAtLeast(t, "sessions_with_a_row", sessions.ofCurrent, 1)
	roll.wantAtLeast(t, "sessions_of_agents_comments_with_a_row", sessions.ofAgentsByCurrent, 1)
	roll.requireNoDeadlockSince(t, deadlocks)
	roll.ended(t, "checks")
}

func TestAPostThatAKilledBuildSentIsStoredOnceWhenTheOtherTakesOver(t *testing.T) {
	t.Parallel()
	roll := newHandOverRoll(t)
	previous, current := roll.startEach(t)
	roll.load = newRollLoad(t, roll.listener, previous)
	roll.leaveSendsToTheOther(t, current, previous)
	roll.ended(t, "the_previous_build_takes_over")
	current = roll.startAsCurrent(t)
	roll.leaveSendsToTheOther(t, previous, current)
	roll.ended(t, "the_current_build_takes_over")
	stop(t, current)
	if sent, want := roll.requireEachAttemptStoredOnce(t), len(roll.load.posts); sent != want {
		t.Errorf("the builds sent %d posts again, want %d: each post once by each build", sent, want)
	}
	roll.requireAttemptsAndQueueAlike(t)
	roll.ended(t, "checks")
}
