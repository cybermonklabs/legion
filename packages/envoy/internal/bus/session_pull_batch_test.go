package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ensuredSession(t *testing.T, consumers *SessionConsumers, sessionID string) string {
	t.Helper()
	agent := contracts.LegacyAgentSubject(sessionID)
	if _, err := consumers.Ensure(testwait.Context(t), sessionID, []string{agent}, 0); err != nil {
		t.Fatalf("ensure the consumer of %s: %v", sessionID, err)
	}
	return agent
}

func (tap *requestTap) requireBatches(t *testing.T, want ...int) {
	t.Helper()
	for i, batch := range want {
		what := fmt.Sprintf("the pull's next request, %d of %d,", i+1, len(want))
		if got := pullRequestOf(t, tap.next(t, what)).Batch; got != batch {
			t.Fatalf("%s asked for %d messages, want %d", what, got, batch)
		}
	}
}

func TestAPullAsksForTwiceAsManyAfterAFilledRequestAndForAsManyAfterOneThatRanOut(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const session = "ses_pull_batches"
	agent := ensuredSession(t, consumers, session)
	tap := tapRequests(t, consumerAPI("MSG.NEXT", fixedName(t, session)))
	consumers.pullExpires, consumers.pullHeartbeat = time.Second, 400*time.Millisecond
	consumers.pullClock = clocktest.New(time.Now())
	var stored []uint64
	for i := range 3 {
		stored = append(stored, publishStored(t, owner, agent, fmt.Sprintf("unread %d", i)))
	}
	pull := pullSession(t, consumers, session)
	for _, seq := range stored {
		if msg := next(t, pull); msg.StreamSeq != seq {
			t.Fatalf("the pull handed on sequence %d, want %d", msg.StreamSeq, seq)
		}
	}
	later := make(chan nextAnswer, 1)
	go func() {
		msg, err := pull.Next(testwait.Context(t))
		later <- nextAnswer{msg, err}
	}()
	tap.requireBatches(t, 1, 2, 4, 4)
	seq := publishStored(t, owner, agent, "after a request that ran out")
	if got := testwait.Receive(t, "the message stored after a request that ran out", later); got.err != nil || got.msg.StreamSeq != seq {
		t.Fatalf("the pull handed on sequence %d, %v; want %d", got.msg.StreamSeq, got.err, seq)
	}
}

func (tap *requestTap) requireQuiet(t *testing.T, what string) {
	t.Helper()
	if msg, err := tap.sub.NextMsg(300 * time.Millisecond); err == nil {
		t.Fatalf("%s the pull sent a request answered on %s asking %+v, want none", what, msg.Reply, pullRequestOf(t, msg))
	}
}

func TestAPullAsksAgainForAsManyAfterAMessageExceedsTheBytesItsRequestHasLeft(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const session = "ses_pull_bytes"
	agent := ensuredSession(t, consumers, session)
	tap := tapRequests(t, consumerAPI("MSG.NEXT", fixedName(t, session)))
	consumers.pullExpires, consumers.pullHeartbeat, consumers.pullMaxBytes = 20*time.Second, time.Second, 2000
	consumers.pullClock = clocktest.New(time.Now())
	stored := []uint64{publishStored(t, owner, agent, "small")}
	for index := range 2 {
		stored = append(stored, publishStored(t, owner, agent, fmt.Sprintf("large %d %s", index, strings.Repeat("x", 1200))))
	}
	pull := pullSession(t, consumers, session)
	for _, seq := range stored {
		if msg := next(t, pull); msg.StreamSeq != seq {
			t.Fatalf("the pull handed on sequence %d, want %d", msg.StreamSeq, seq)
		}
	}
	tap.requireBatches(t, 1, 2, 2)
	tap.requireQuiet(t, "while its third request waits")
	if waiting := consumerInfo(t, consumers, session).NumWaiting; waiting != 1 {
		t.Fatalf("%d requests wait, want the pull's third one alone", waiting)
	}
}

func TestAPullRenewsOnceForEachEndOfItsOwnRequestAndForNoEndOfAnother(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	const session = "ses_pull_ends"
	ensuredSession(t, consumers, session)
	name := fixedName(t, session)
	tap := tapRequests(t, consumerAPI("MSG.NEXT", name))
	consumers.pullClock = clocktest.New(time.Now())
	lineage := consumers.NewInbox() + "." + name
	pull := pullSessionNamed(t, consumers, session, name, PullInbox(lineage))
	nextCtx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = pull.Next(nextCtx)
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
	sender := testnats.Connect(t, testnats.URL(t))
	end := func(reply, status, description string) {
		t.Helper()
		read := pull.handled.Load()
		if err := sender.PublishMsg(&nats.Msg{Subject: reply, Header: nats.Header{"Status": {status}, "Description": {description}}}); err != nil {
			t.Fatalf("send %s %s on %s: %v", status, description, reply, err)
		}
		testwait.Until(t, fmt.Sprintf("the pull to read %s %s on %s", status, description, reply), func() (string, bool) {
			return fmt.Sprintf("the pull read %d messages", pull.handled.Load()), pull.handled.Load() > read
		})
	}
	reply := tap.next(t, "the pull's first request").Reply
	for _, ending := range []struct {
		status, description string
		batch               int
	}{
		{pullStatusExpired, "Request Timeout", 1},
		{pullStatusConflict, pullLeadershipChange, 1},
		{pullStatusConflict, pullBytesExceeded, 1},
		{pullStatusConflict, pullBatchCompleted, 2},
	} {
		end(lineage+".another", ending.status, ending.description)
		tap.requireQuiet(t, fmt.Sprintf("after %s %s of another request", ending.status, ending.description))
		end(reply, ending.status, ending.description)
		request := tap.next(t, fmt.Sprintf("the request after %s %s", ending.status, ending.description))
		if got := pullRequestOf(t, request).Batch; got != ending.batch {
			t.Fatalf("after %s %s the pull asked for %d messages, want %d", ending.status, ending.description, got, ending.batch)
		}
		ended := reply
		reply = request.Reply
		end(ended, ending.status, ending.description)
		tap.requireQuiet(t, fmt.Sprintf("after %s %s again of the request that ended", ending.status, ending.description))
	}
}

func TestAPullWhoseRequestEndsUnansweredCallsItselfStalledAndAsksNoMore(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const session = "ses_pull_unanswered"
	agent := ensuredSession(t, consumers, session)
	tap := tapRequests(t, consumerAPI("MSG.NEXT", fixedName(t, session)))
	consumers.pullExpires, consumers.pullHeartbeat = 30*time.Second, 500*time.Millisecond
	pull := pullSession(t, consumers, session)
	tap.next(t, "the pull's request")
	conn := pull.watch.conn
	if err := pull.sub.Unsubscribe(); err != nil {
		t.Fatalf("end the pull's inbox subscription: %v", err)
	}
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush the end of the subscription: %v", err)
	}
	seq := publishStored(t, owner, agent, "kept while no request waits")
	testwait.Until(t, "the server to drop the request no subscription answers", func() (string, bool) {
		waiting := consumerInfo(t, consumers, session).NumWaiting
		return fmt.Sprintf("%d requests wait", waiting), waiting == 0
	})
	sub, err := conn.Subscribe(pull.inbox, pull.receive)
	if err != nil {
		t.Fatalf("subscribe the pull's inbox again: %v", err)
	}
	pull.sub = sub
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := pull.Next(testwait.Context(t))
		answered <- err
	}()
	bound := 4*consumers.pullHeartbeat + 2*time.Second
	select {
	case err := <-answered:
		if !errors.Is(err, ErrSessionPullStalled) {
			t.Fatalf("the pull whose request ended unanswered answered %v, want ErrSessionPullStalled", err)
		}
	case <-time.After(bound):
		t.Fatalf("the pull whose request ended unanswered answered nothing within %v, want ErrSessionPullStalled after two heartbeats", bound)
	}
	tap.requireQuiet(t, "once it called itself stalled")
	pull.Stop()
	again := pullSession(t, consumers, session)
	tap.next(t, "the next pull's request")
	if msg := next(t, again); msg.StreamSeq != seq {
		t.Fatalf("the next pull handed on sequence %d, want %d", msg.StreamSeq, seq)
	}
	tap.requireQuiet(t, "after the message the server kept")
}

func TestEachLineagePullHearsItsOwn503WhileItsCopiesAreSubscribedOnItsConnection(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	var taken atomic.Int32
	pulls := make([]*SessionPull, 16)
	for i := range pulls {
		session := fmt.Sprintf("ses_untaken_copied_%d", i)
		name := fixedName(t, session)
		lineage := consumers.NewInbox() + "." + name
		if _, err := consumers.SubscribeCopies(lineage+".*", func(msg *nats.Msg) {
			if status, _ := pullStatus(msg); status == pullStatusNoResponders {
				taken.Add(1)
			}
		}); err != nil {
			t.Fatalf("subscribe the copies of %s: %v", lineage, err)
		}
		pulls[i] = pullSessionNamed(t, consumers, session, name, PullInbox(lineage))
	}
	heard := func() int {
		n := 0
		for _, pull := range pulls {
			pull.mu.Lock()
			for _, msg := range pull.queue {
				if status, _ := pullStatus(msg); status == pullStatusNoResponders {
					n++
					break
				}
			}
			pull.mu.Unlock()
		}
		return n
	}
	testwait.Until(t, "the server's 503 to each pull's first request, sent while no consumer exists", func() (string, bool) {
		n, lost := heard(), int(taken.Load())
		return fmt.Sprintf("%d pulls heard their 503 and the copies took %d", n, lost), n+lost == len(pulls)
	})
	if lost := taken.Load(); lost > 0 {
		t.Fatalf("the copies subscriptions took %d of the %d 503s, which their pulls never heard; want each pull to hear its own", lost, len(pulls))
	}
}
func TestAPullTakesAllThatARestartPutBackThoughTheConsumerNowTakesFewer(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session, putBack, most = "ses_pull_put_back", 20, 16
	agent := ensuredSession(t, consumers, session)
	var stored []uint64
	for i := range putBack {
		stored = append(stored, publishStored(t, owner, agent, fmt.Sprintf("unread %d", i)))
	}
	ended := pullSession(t, consumers, session)
	for range putBack {
		next(t, ended)
	}
	ended.Stop()
	consumers.SetMaxAckPending(most)
	start, err := consumers.RestartAtFloor(ctx, session, []string{agent})
	if err != nil || start.Requeued != putBack {
		t.Fatalf("the restart put %d messages back, %v; want %d", start.Requeued, err, putBack)
	}
	later := publishStored(t, owner, agent, "stored after the restart")
	tap := tapRequests(t, consumerAPI("MSG.NEXT", start.Name))
	pull, err := consumers.Pull(ctx, session, start.Name, PullRequeued(start.Requeued))
	if err != nil {
		t.Fatalf("pull what the restart put back: %v", err)
	}
	t.Cleanup(pull.Stop)
	if came, err := pull.AwaitRequeued(ctx, start); err != nil || came != putBack {
		t.Fatalf("%d of the messages put back came, %v; want %d", came, err, putBack)
	}
	for _, seq := range stored {
		msg := next(t, pull)
		if msg.StreamSeq != seq {
			t.Fatalf("the pull handed on sequence %d, want %d", msg.StreamSeq, seq)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("acknowledge %d: %v", seq, err)
		}
	}
	if msg := next(t, pull); msg.StreamSeq != later {
		t.Fatalf("behind what was put back the pull handed on sequence %d, want %d", msg.StreamSeq, later)
	}
	tap.requireBatches(t, putBack, 2*putBack)
}

func TestAPullOnTheClientsDefaultsExpiresAfter30SecondsWithAHeartbeatEach15(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	const session = "ses_pull_defaults"
	if _, err := consumers.Ensure(context.Background(), session, []string{contracts.LegacyAgentSubject(session)}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	name, _ := SessionConsumerName(session)
	tap := tapRequests(t, consumerAPI("MSG.NEXT", name))
	pull, err := consumers.Pull(testwait.Context(t), session, fixedName(t, session))
	if err != nil {
		t.Fatalf("pull %s: %v", session, err)
	}
	t.Cleanup(pull.Stop)
	var asked struct {
		Expires   time.Duration `json:"expires"`
		Heartbeat time.Duration `json:"idle_heartbeat"`
	}
	if err := json.Unmarshal(tap.next(t, "the pull's first request").Data, &asked); err != nil {
		t.Fatalf("decode the pull's first request: %v", err)
	}
	if asked.Expires != 30*time.Second || asked.Heartbeat != 15*time.Second {
		t.Fatalf("the pull asked for an expiry of %s and a heartbeat of %s, want 30 s and 15 s", asked.Expires, asked.Heartbeat)
	}
}

type requestTap struct {
	sub *nats.Subscription
}

func tapRequests(t *testing.T, subject string) *requestTap {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to the pull requests on %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	return &requestTap{sub: sub}
}

func (tap *requestTap) next(t *testing.T, what string) *nats.Msg {
	t.Helper()
	msg, err := tap.sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return msg
}

func pullRequestOf(t *testing.T, msg *nats.Msg) sessionPullRequest {
	t.Helper()
	var body sessionPullRequest
	if err := json.Unmarshal(msg.Data, &body); err != nil {
		t.Fatalf("decode the pull request on %s: %v", msg.Subject, err)
	}
	return body
}
