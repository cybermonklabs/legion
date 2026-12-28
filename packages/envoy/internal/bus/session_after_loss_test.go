package bus

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func leavePullRequestWaiting(t *testing.T, owner *Client, consumers *SessionConsumers, consumer string) {
	t.Helper()
	conn := owner.Connection()
	inbox := conn.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe the pull's inbox: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+Stream+"."+consumer, inbox, []byte(`{"batch":1}`)); err != nil {
		t.Fatalf("send the pull request: %v", err)
	}
	waitUntil(t, "the pull request to wait on the consumer", func() (bool, string) {
		info, err := consumers.info(testwait.Context(t), consumer)
		if err != nil {
			return false, err.Error()
		}
		return info.NumWaiting == 1, fmt.Sprintf("%d wait", info.NumWaiting)
	})
}

func TestAConsumerMadeAfterALossGetsNoAckedMessageAgainWhenARestartMakesItAgain(t *testing.T) {
	t.Parallel()
	const added = "notifications.team.two-skips-added"
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, tc := range []struct {
			name    string
			restart func(t *testing.T, r *twoSessions) (SessionConsumerStart, error)
		}{
			{"a pull request waits", func(t *testing.T, r *twoSessions) (SessionConsumerStart, error) {
				t.Helper()
				leavePullRequestWaiting(t, r.owner, r.listener, r.first.consumer)
				return r.listener.RestartAtFloorDroppingRequests(testwait.Context(t), r.first.id, []string{r.first.agent})
			}},
			{"its filter changed", func(t *testing.T, r *twoSessions) (SessionConsumerStart, error) {
				t.Helper()
				publishStored(t, r.owner, r.first.agent, "not acked")
				pull := pullSessionNamed(t, r.listener, r.first.id, r.first.consumer)
				next(t, pull)
				pull.Stop()
				waitForAckPending(t, r.listener, r.first.id, 1)
				return r.listener.RestartAtFloor(testwait.Context(t), r.first.id, []string{r.first.agent, added})
			}},
			{"the server lost it", func(t *testing.T, r *twoSessions) (SessionConsumerStart, error) {
				t.Helper()
				r.listener.SetUpdateFault(func(string) error { return jetstream.ErrConsumerDoesNotExist })
				defer r.listener.SetUpdateFault(nil)
				return r.listener.RestartAtFloor(testwait.Context(t), r.first.id, []string{r.first.agent, added})
			}},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				srv, uri := testnats.Start(t)
				r := startTwoSessions(t, uri, mode)
				r.loseEveryMessage(t, srv)
				after := r.startRelay(t, r.listener)
				if known := r.listener.carriedLosses(); !after.Created || after.StartSeq != 1 || len(known) != 1 {
					t.Fatalf("set-up: the restart after the loss = %+v, the listener knows the losses %v; want the consumer made again at the first message after the one loss", after, known)
				}
				r.first.consumer = after.Name
				pull := pullSessionNamed(t, r.listener, r.first.id, r.first.consumer)
				var acked []uint64
				for _, seq := range []uint64{1, 3} {
					if err := requireNext(t, pull, seq, "a message stored after the loss").Ack(); err != nil {
						t.Fatalf("ack %d: %v", seq, err)
					}
					acked = append(acked, seq)
				}
				pull.Stop()
				acked = append(acked, r.catchUp(t)...)
				start, err := tc.restart(t, r)
				if err != nil || !start.Created {
					t.Fatalf("set-up: the restart = %+v, %v; want the consumer made again", start, err)
				}
				r.requireNoneAgain(t, r.listener, start, acked)
			})
		}
	}
}
