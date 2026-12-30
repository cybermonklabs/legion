//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPullWaitsForNoReturnedMessageBehindANewerOne(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_none_returned"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	consumers.SetRequeueFault(func() bool { return true })
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || start.Requeued != 1 {
		t.Fatalf("RestartAtFloor = %+v, %v; want one message to put back", start, err)
	}
	later := publishStored(t, owner, filters[0], "later")
	again := pullSession(t, consumers, session)
	if came, err := again.AwaitRequeued(ctx, start); err != nil || came != 0 {
		t.Fatalf("AwaitRequeued = %d, %v; want 0: the server put nothing back", came, err)
	}
	requireNext(t, again, later, "the newer message, kept for the first Next")
}

func TestARestartWhoseConsumerIsRemovedUnderItLosesNoMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		plant func(*SessionConsumers, func())
	}{
		{"before its first update", func(s *SessionConsumers, remove func()) {
			s.SetRequeueFault(func() bool { remove(); return false })
		}},
		{"between its two updates", func(s *SessionConsumers, remove func()) {
			s.SetRequeueHold(func(context.Context) error { remove(); return nil })
		}},
	} {
		for _, mode := range []string{"fixed", "fresh"} {
			t.Run(row.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				var owner *Client
				var consumers *SessionConsumers
				if mode == "fresh" {
					owner, consumers, _ = freshSessionConsumersOnStream(t)
				} else {
					owner, consumers = sessionConsumersOnStream(t)
				}
				ctx := testwait.Context(t)
				const session = "ses_removed_under_restart"
				filters := []string{contracts.LegacyAgentSubject(session)}
				created, err := consumers.Ensure(ctx, session, filters, 0)
				if err != nil {
					t.Fatalf("ensure: %v", err)
				}
				held := publishStored(t, owner, filters[0], "held")
				pull := pullSessionNamed(t, consumers, session, created.Name)
				requireNext(t, pull, held, "the message stored for the session")
				pull.Stop()
				waitForAckPending(t, consumers, session, 1)
				row.plant(consumers, func() {
					if err := owner.JS().DeleteConsumer(Stream, created.Name); err != nil {
						t.Errorf("remove the consumer under the restart: %v", err)
					}
				})
				start, err := consumers.RestartAtFloor(ctx, session, filters)
				if err != nil || !start.Created || start.StartSeq != held {
					t.Fatalf("RestartAtFloor = %+v, %v; want the consumer created again at the unconfirmed message %d", start, err, held)
				}
				requireNext(t, pullSessionNamed(t, consumers, session, start.Name), held, "the unconfirmed message, which the removed consumer still owed")
			})
		}
	}
}

func TestARestartLeavesNoShortAckWaitUnderAnotherRelaysPull(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_pull_after_check"
	filters := []string{contracts.LegacyAgentSubject(session)}
	created, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	checked := waitForAckPending(t, consumers, session, 1)

	other := pullSessionNamed(t, consumers, session, created.Name)
	waitUntil(t, "the other relay's pull request to wait", func() (bool, string) {
		waiting := consumerInfo(t, consumers, session).NumWaiting
		return waiting > 0, fmt.Sprintf("NumWaiting %d", waiting)
	})
	if _, cause, past, err := consumers.keepAtFloor(ctx, session, created.Name, checked, SessionConsumerFilters(SessionOwnSubjects(session), filters), consumers.joinStreamRead()); err != nil || cause != recreateWaitingRequest || past != nil {
		t.Fatalf("keepAtFloor, whose check read no waiting request before another relay's pull came = %q, %+v, %v; want the consumer made again for %q", cause, past, err, recreateWaitingRequest)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	later := publishStored(t, owner, filters[0], "later")
	for again := 0; ; again++ {
		if msg := next(t, other); msg.StreamSeq == later {
			break
		}
		if again == 2 {
			t.Fatalf("the other relay was handed the unacknowledged message %d times more, want at most twice", again+1)
		}
	}
	other.Stop()

	stopped, stop := context.WithCancel(ctx)
	defer stop()
	consumers.SetRequeueHold(func(ctx context.Context) error {
		stop()
		return context.Cause(ctx)
	})
	waitUntil(t, "the other relay's pull request to go", func() (bool, string) {
		waiting := consumerInfo(t, consumers, session).NumWaiting
		return waiting == 0, fmt.Sprintf("NumWaiting %d", waiting)
	})
	if start, err := consumers.RestartAtFloor(stopped, session, filters); !errors.Is(err, context.Canceled) {
		t.Fatalf("RestartAtFloor stopped between its two updates = %+v, %v; want its caller's cancellation", start, err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
}

func TestARestartThatOutlivesItsRelayKeepsATopicAnotherListenerAdded(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fixed", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var owner *Client
			var consumers *SessionConsumers
			var options []ConnectOption
			if mode == "fresh" {
				owner, consumers, _ = freshSessionConsumersOnStream(t)
				options = append(options, WithConsumerNames(consumernames.ModeFresh))
			} else {
				owner, consumers = sessionConsumersOnStream(t)
			}
			other, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t, options...)...)
			if err != nil {
				t.Fatalf("connect the other listener's session consumers: %v", err)
			}
			t.Cleanup(other.Close)
			other.ackWait = consumers.ackWait
			ctx := testwait.Context(t)
			session := "ses_topic_added_" + mode
			filters := []string{contracts.LegacyAgentSubject(session)}
			wider := append(slices.Clone(filters), "notifications.github.example.repository.pr.1")
			created, err := consumers.Ensure(ctx, session, filters, 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			held := publishStored(t, owner, filters[0], "held")
			pull := pullSessionNamed(t, consumers, session, created.Name)
			requireNext(t, pull, held, "the message stored for the session")
			pull.Stop()
			waitForAckPending(t, consumers, session, 1)

			relay, end := context.WithCancel(ctx)
			defer end()
			var added error
			consumers.SetRequeueHold(func(relay context.Context) error {
				added = other.UpdateFilter(ctx, session, wider)
				end()
				return context.Cause(relay)
			})
			start, err := consumers.RestartAtFloor(relay, session, filters)
			if added != nil {
				t.Fatalf("the other listener's topic: %v", added)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("RestartAtFloor of a relay that ended between its two updates = %+v, %v; want its caller's cancellation", start, err)
			}
			want := SessionConsumerFilters(SessionOwnSubjects(session), wider)
			if got := consumerInfo(t, other, session).Config.FilterSubjects; !slices.Equal(got, want) {
				t.Errorf("after the ended relay's second update the consumer filters on %v, want the other listener's %v", got, want)
			}
			requireAckWait(t, other, session, consumers.ackWait)
		})
	}
}

func TestARestartThatOutlivesItsRelayKeepsItsPlaceWhereItsConsumerIsGone(t *testing.T) {
	t.Parallel()
	const session = "ses_gone_under_ended_relay"
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
	relay, end := context.WithCancel(ctx)
	defer end()
	var removed error
	consumers.SetRequeueHold(func(relay context.Context) error {
		removed = owner.JS().DeleteConsumer(Stream, fixedName(t, session))
		end()
		return context.Cause(relay)
	})
	if start, err := consumers.RestartAtFloor(relay, session, filters); err == nil || removed != nil {
		t.Fatalf("RestartAtFloor of a relay that ended as its consumer was removed (%v) = %+v, want an error", removed, start)
	}
	consumers.SetRequeueHold(nil)

	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("the next relay's RestartAtFloor = %+v, %v; want the consumer created at the unconfirmed message %d", start, err, held)
	}
	requireNext(t, pullSession(t, consumers, session), held, "the unconfirmed message, which the removed consumer still owed")
}

func TestAnAcknowledgementOfAnEarlierDeliveryHidesNoMissingMessage(t *testing.T) {
	t.Parallel()
	const returned, missing = 0, 1
	for _, row := range []struct {
		name  string
		acked []int
		want  int
	}{
		{name: "no acknowledgement", want: 1},
		{name: "of the one that came", acked: []int{returned}, want: 1},
		{name: "of the missing one, which a leader answers too whose replicas have yet to store that of the other", acked: []int{missing}, want: 1},
		{name: "of both", acked: []int{returned, missing}, want: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			const session = "ses_late_ack"
			filters := []string{contracts.LegacyAgentSubject(session)}
			if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			stored := []uint64{returned: publishStored(t, owner, filters[0], "returned"), missing: publishStored(t, owner, filters[0], "missing")}
			pull := pullSession(t, consumers, session, PullRequeued(len(stored)))
			var held []SessionMessage
			for _, want := range stored {
				held = append(held, requireNext(t, pull, want, "the messages stored for the session"))
			}
			pull.Stop()
			if err := held[returned].NakWithDelay(0); err != nil {
				t.Fatalf("return the message at %d: %v", stored[returned], err)
			}
			waitForAckPending(t, consumers, session, len(stored))
			consumers.SetRequeueFault(func() bool { return true })
			start, err := consumers.RestartAtFloor(ctx, session, filters)
			if err != nil || start.Requeued != len(stored) {
				t.Fatalf("RestartAtFloor = %+v, %v; want %d messages to put back", start, err, len(stored))
			}
			came, err := pullSession(t, consumers, session, PullRequeued(start.Requeued)).AwaitRequeued(ctx, start)
			if err != nil || came != 1 {
				t.Fatalf("AwaitRequeued = %d, %v; want only the one at %d", came, err, stored[returned])
			}
			for _, acked := range row.acked {
				if err := owner.Conn.Publish(held[acked].SessionAcker.(sessionAck).msg.Reply, nil); err != nil {
					t.Fatalf("acknowledge the first delivery of the message at %d: %v", stored[acked], err)
				}
			}
			waitForAckPending(t, consumers, session, len(stored)-len(row.acked))

			if got, err := consumers.NotReturned(ctx, start, came); err != nil || got != row.want {
				t.Errorf("NotReturned = %d, %v; want %d", got, err, row.want)
			}
		})
	}
}
