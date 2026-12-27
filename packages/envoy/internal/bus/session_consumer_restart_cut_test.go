package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARestartCutAfterItsDeleteSkipsNoMessageTheSessionNeverSaw(t *testing.T) {
	t.Parallel()
	for _, cut := range []struct {
		name string
		arm  func(consumers *SessionConsumers, stop context.CancelFunc)
	}{
		{"the process ends before the create", func(consumers *SessionConsumers, _ context.CancelFunc) {
			consumers.SetCreateFault(func(string) error { return errors.New("the process ended") })
		}},
		{"an ordinary stop after the delete's answer", func(consumers *SessionConsumers, stop context.CancelFunc) {
			consumers.SetDeleteAnswerFault(func(string) error {
				stop()
				return nil
			})
		}},
		{"an ordinary stop before the delete's answer", func(consumers *SessionConsumers, stop context.CancelFunc) {
			consumers.SetDeleteAnswerFault(func(string) error {
				stop()
				return context.Canceled
			})
		}},
	} {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(func() { closeClient(t, owner) })
			listener := func() *SessionConsumers {
				consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
				if err != nil {
					t.Fatalf("connect a listener's session consumers: %v", err)
				}
				t.Cleanup(consumers.Close)
				consumers.ackWait = pastTheDeadline(t)
				return consumers
			}
			ctx := testwait.Context(t)
			const session = "ses_restart_cut"
			agent := contracts.LegacyAgentSubject(session)
			filters := []string{agent}

			ending := listener()
			if _, err := ending.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			unseen := publishStored(t, owner, agent, "unseen")
			finished := publishStored(t, owner, agent, "finished")
			pull := pullSession(t, ending, session)
			requireNext(t, pull, unseen, "the message the relay holds back from the session")
			if err := requireNext(t, pull, finished, "the later message the session finishes").Ack(); err != nil {
				t.Fatalf("ack %d: %v", finished, err)
			}
			pull.Stop()
			waitForAckPending(t, ending, session, 1)
			waitForStoredState(t, owner, session)

			relay, stop := context.WithCancel(ctx)
			defer stop()
			cut.arm(ending, stop)
			if start, err := ending.RestartAtFloor(relay, session, filters); err == nil {
				t.Fatalf("the restart was not cut: %+v", start)
			}
			ending.Close()

			following := listener()
			later := publishStored(t, owner, agent, "later")
			start, err := following.Ensure(ctx, session, filters, finished+1)
			if err != nil {
				t.Fatalf("the next listener's create for the resume point %d: %v", finished, err)
			}
			pull = pullSession(t, following, session)
			if msg := next(t, pull); msg.StreamSeq != unseen {
				t.Fatalf("the next listener created the consumer at %d for the resume point %d, and it first delivered %d (the later message is %d); want %d, which the session never saw", start.StartSeq, finished, msg.StreamSeq, later, unseen)
			}
		})
	}
}
