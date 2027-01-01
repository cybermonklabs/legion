//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReadThatFindsNoConsumerKeepsTheMarkOfALaterUnansweredUpdate holds the server's answer to a read of a session's
// consumer, that it holds none, until the consumer is made again and an update of its filter is left with no answer.
// Neither read holds the session's lock, so its late answer says nothing of that update. The call after it sends the
// topics again, although the consumer shows them: the update with no answer lands late, and must not be the last word
// on the filter.
func TestAReadThatFindsNoConsumerKeepsTheMarkOfALaterUnansweredUpdate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		read          func(ctx context.Context, t *testing.T, consumers *SessionConsumers, session string) func() error
	}{
		{"a pull after a 503", "ses_gone_mark_pull", func(ctx context.Context, t *testing.T, consumers *SessionConsumers, session string) func() error {
			pull := pullSession(t, consumers, session)
			return func() error {
				_, err := pull.Next(ctx)
				return err
			}
		}},
		{"info", "ses_gone_mark_info", func(ctx context.Context, _ *testing.T, consumers *SessionConsumers, session string) func() error {
			return func() error {
				_, err := consumers.Info(ctx, session)
				return err
			}
		}},
		{"an adoption's read of the consumer its restart read", "ses_gone_mark_adopt", func(ctx context.Context, t *testing.T, consumers *SessionConsumers, session string) func() error {
			pull := pullSession(t, consumers, session, PullDeferred())
			delivered := &nats.Msg{Subject: pull.inbox, Reply: fmt.Sprintf("$JS.ACK.%s.%s.1.1.1.%d.0", Stream, fixedName(t, session), time.Now().UnixNano()), Sub: pull.sub}
			pull.mu.Lock()
			pull.queue = append(pull.queue, delivered)
			pull.mu.Unlock()
			return func() error {
				began := time.Now()
				read, _, err := pull.restartRead(ctx, SessionConsumerStart{ReadDelivered: 1, CreatedAt: time.Now()})
				if waited := time.Since(began); err == nil && read == 0 && waited >= SessionConsumerCallTimeout {
					err = fmt.Errorf("the adoption's read ended %s after it began, past its bound, so its answer is unknown", waited)
				} else if err == nil && read == 0 {
					err = fmt.Errorf("%w: the adoption dropped none of what its restart read", ErrSessionConsumerNotFound)
				}
				return err
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holdMarkOverLateRead(t, row.session, row.read)
		})
	}
}

func holdMarkOverLateRead(t *testing.T, session string, read func(context.Context, *testing.T, *SessionConsumers, string) func() error) {
	t.Helper()
	ctx := testwait.Context(t)
	rig := startLateUpdateRig(t, session)
	consumers := rig.consumers
	if _, err := consumers.Ensure(ctx, session, twoFollows, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := rig.owner.JS().DeleteConsumer(Stream, rig.name); err != nil {
		t.Fatalf("delete the consumer: %v", err)
	}

	asked, answer := rig.answerLate(t, rig.reads, func(*nats.Msg) ([]byte, error) {
		return []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":404,"err_code":10014,"description":"consumer not found"}}`), nil
	})
	late := read(ctx, t, consumers, session)
	ended := make(chan error, 1)
	go func() { ended <- late() }()
	if err := testwait.Receive(t, "the read of the consumer that is gone", asked); err != nil {
		t.Fatalf("control: the late answer to the read: %v", err)
	}

	if made, err := consumers.Ensure(ctx, session, twoFollows, 0); err != nil || !made.Created {
		t.Fatalf("control: Ensure while the read waits for its answer = %+v, %v; want the consumer made again", made, err)
	}
	land := rig.leaveUpdateUnanswered(t)

	answer()
	if err := testwait.Receive(t, "the end of the read whose consumer was gone", ended); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("control: the read told that the consumer is gone = %v, want %v", err, ErrSessionConsumerNotFound)
	}
	rig.requireLateUpdateCorrected(t, land)
}

// TestACreateAnsweredLateKeepsTheMarkOfALaterUnansweredUpdate holds the server's answer to a create, which made the
// consumer, until an update of the consumer's filter is left with no answer. The create's late answer says nothing of
// that update: the call after it sends the topics again, although the consumer shows them.
func TestACreateAnsweredLateKeepsTheMarkOfALaterUnansweredUpdate(t *testing.T) {
	t.Parallel()
	const session = "ses_gone_mark_create"
	ctx := testwait.Context(t)
	rig := startLateUpdateRig(t, session)
	consumers := rig.consumers

	made, answer := rig.answerLate(t, rig.writes, func(request *nats.Msg) ([]byte, error) {
		reply, err := rig.owner.Connection().RequestWithContext(ctx, consumerAPI("CREATE", rig.name), request.Data)
		if err != nil {
			return nil, err
		}
		return reply.Data, nil
	})
	type ensured struct {
		start SessionConsumerStart
		err   error
	}
	ended := make(chan ensured, 1)
	go func() {
		start, err := consumers.Ensure(ctx, session, twoFollows, 0)
		ended <- ensured{start, err}
	}()
	if err := testwait.Receive(t, "the server to make the consumer", made); err != nil {
		t.Fatalf("control: the create that the server answers late: %v", err)
	}
	land := rig.leaveUpdateUnanswered(t)

	answer()
	if got := testwait.Receive(t, "the end of the create", ended); got.err != nil || !got.start.Created {
		t.Fatalf("control: the create whose answer came late = %+v, %v; want the consumer made", got.start, got.err)
	}
	rig.requireLateUpdateCorrected(t, land)
}

type lateUpdateRig struct {
	owner         *Client
	consumers     *SessionConsumers
	reads, writes *testnats.UnansweredRelay
	session, name string
}

func startLateUpdateRig(t *testing.T, session string) *lateUpdateRig {
	t.Helper()
	uri, name := testnats.URL(t), fixedName(t, session)
	reads := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("INFO", name))
	writes := testnats.StartUnansweredRelayOn(t, reads.URL(), consumerAPI("CREATE", name))
	fake := clocktest.New(time.Now())
	owner, consumers := sessionConsumersThrough(t, uri, writes.URL(), WithClock(fake))
	consumers.pullClock = fake
	return &lateUpdateRig{owner: owner, consumers: consumers, reads: reads, writes: writes, session: session, name: name}
}

func (rig *lateUpdateRig) answerLate(t *testing.T, relay *testnats.UnansweredRelay, with func(*nats.Msg) ([]byte, error)) (<-chan error, func()) {
	t.Helper()
	late := "test.consumer.late." + rig.session
	asked, release := make(chan error, 1), make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	t.Cleanup(answer)
	conn := rig.owner.Connection()
	if _, err := conn.Subscribe(late, func(msg *nats.Msg) {
		data, err := with(msg)
		asked <- err
		<-release
		_ = msg.Respond(data)
	}); err != nil {
		t.Fatalf("answer %s: %v", relay.Subject(), err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the answerer of %s: %v", relay.Subject(), err)
	}
	relay.Misdirect(0, 1, late)
	return asked, answer
}

func (rig *lateUpdateRig) leaveUpdateUnanswered(t *testing.T) (land func()) {
	t.Helper()
	followed := consumerInfo(t, rig.consumers, rig.session).Config.FilterSubjects
	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	rig.writes.HoldNext(release)
	call, giveUp := context.WithCancel(testwait.Context(t))
	defer giveUp()
	left := make(chan error, 1)
	go func() { left <- rig.consumers.UpdateFilter(call, rig.session, twoFollows[1:]) }()
	testwait.Until(t, "the update without the left topic to be sent", func() (int, bool) {
		sent := rig.writes.Sent()
		return sent, sent == 1
	})
	giveUp()
	if err := testwait.Receive(t, "the update to end with its call", left); !errors.Is(err, context.Canceled) {
		t.Fatalf("control: the update that got no answer = %v, want the end of its call", err)
	}
	if rig.consumers.filterUnanswered(rig.name).filters == nil {
		t.Fatal("control: the update that got no answer left no mark")
	}
	return sync.OnceFunc(func() {
		unhold()
		testwait.Until(t, "the held update to land", func() ([]string, bool) {
			shown := consumerInfo(t, rig.consumers, rig.session).Config.FilterSubjects
			return shown, len(shown) < len(followed)
		})
	})
}

func (rig *lateUpdateRig) requireLateUpdateCorrected(t *testing.T, land func()) {
	t.Helper()
	followed := consumerInfo(t, rig.consumers, rig.session).Config.FilterSubjects
	rig.consumers.SetUpdateFault(func(string) error {
		land()
		return nil
	})
	start, err := rig.consumers.Ensure(testwait.Context(t), rig.session, twoFollows, 0)
	if err != nil {
		t.Fatalf("ensure the topic followed again: %v", err)
	}
	land()
	if shown := consumerInfo(t, rig.consumers, rig.session).Config.FilterSubjects; !slices.Equal(shown, followed) {
		t.Fatalf("the consumer filters on %v once the update that got no answer has landed, want %v; the call before it answered %+v", shown, followed, start)
	}
}
