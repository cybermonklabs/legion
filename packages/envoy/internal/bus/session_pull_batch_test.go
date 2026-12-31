package bus

import (
	"context"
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

func TestAPullHoldsItsRequestWhileAFrameWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		end   func(t *testing.T, consumers *SessionConsumers, pull *SessionPull, cancel context.CancelFunc)
		asks  int
		ended error
	}{
		{name: "the session answers", asks: SessionConsumerMaxAckPending, end: func(_ *testing.T, _ *SessionConsumers, pull *SessionPull, _ context.CancelFunc) {
			pull.FrameAnswered(false)
		}},
		{name: "the listener withholds the frame", asks: 2, end: func(_ *testing.T, _ *SessionConsumers, pull *SessionPull, _ context.CancelFunc) {
			pull.FrameAnswered(true)
		}},
		{name: "the caller's context ends", ended: context.Canceled, end: func(_ *testing.T, _ *SessionConsumers, _ *SessionPull, cancel context.CancelFunc) {
			cancel()
		}},
		{name: "the connection is lost", ended: ErrSessionPullReconnected, end: func(t *testing.T, consumers *SessionConsumers, _ *SessionPull, _ context.CancelFunc) {
			if err := consumers.ForceReconnect(); err != nil {
				t.Errorf("reconnect: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			const session = "ses_pull_holds"
			agent := ensuredSession(t, consumers, session)
			tap := tapRequests(t, consumerAPI("MSG.NEXT", fixedName(t, session)))
			beats := clocktest.New(time.Now())
			consumers.pullClock = beats
			first, second := publishStored(t, owner, agent, "first"), publishStored(t, owner, agent, "second")
			pull := pullSession(t, consumers, session)
			if msg := next(t, pull); msg.StreamSeq != first {
				t.Fatalf("the pull handed on sequence %d, want %d", msg.StreamSeq, first)
			}
			testwait.Until(t, "the server's 409 Batch Completed after the first message", func() (string, bool) {
				pull.mu.Lock()
				defer pull.mu.Unlock()
				for _, msg := range pull.queue {
					if status, description := pullStatus(msg); status == pullStatusConflict && description == pullBatchCompleted {
						return "the pull holds it", true
					}
				}
				return fmt.Sprintf("the pull holds %d answers, none of them the 409", len(pull.queue)), false
			})
			pull.FrameSent()
			beats.Advance(10 * consumers.pullHeartbeat)
			holds := make(chan struct{}, 1)
			pull.beforeWait = func() {
				select {
				case holds <- struct{}{}:
				default:
				}
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			answered := make(chan nextAnswer, 1)
			go func() {
				msg, err := pull.Next(ctx)
				answered <- nextAnswer{msg, err}
			}()
			select {
			case <-holds:
			case got := <-answered:
				t.Fatalf("the pull that a frame waits on, silent for ten heartbeats, answered sequence %d, %v; want it to hold", got.msg.StreamSeq, got.err)
			}
			tap.requireBatches(t, 1)
			row.end(t, consumers, pull, cancel)
			got := testwait.Receive(t, "the pull's Next to end", answered)
			if row.ended != nil {
				if !errors.Is(got.err, row.ended) {
					t.Fatalf("the holding pull ended with %v, want %v", got.err, row.ended)
				}
				return
			}
			if got.err != nil || got.msg.StreamSeq != second {
				t.Fatalf("the pull handed on sequence %d, %v; want %d", got.msg.StreamSeq, got.err, second)
			}
			tap.requireBatches(t, row.asks)
		})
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
