package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	pull, err := consumers.Pull(ctx, session, start.Name, nil, PullRequeued(start.Requeued))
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
	pull, err := consumers.Pull(testwait.Context(t), session, fixedName(t, session), nil)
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
