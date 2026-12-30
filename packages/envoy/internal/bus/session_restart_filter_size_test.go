package bus

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	longListFollows    = 100
	longListMaxPayload = 14_000
)

func TestARestartWhoseFilterIsTooLargeKeepsTheConsumersFilterAndDelivers(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name                                            string
		fresh, held, waiting, unfollowed, createsFailed bool
	}{
		{name: "nothing awaits an acknowledgement"},
		{name: "a message awaits an acknowledgement", held: true},
		{name: "a message awaits an acknowledgement, after a probe found one outside the filter", held: true, unfollowed: true},
		{name: "a pull request waits too, so the consumer is made again", held: true, waiting: true},
		{name: "the create after the delete fails, then the restart comes again", held: true, waiting: true, createsFailed: true},
		{name: "fresh names, a message awaits an acknowledgement", fresh: true, held: true},
		{name: "fresh names, a pull request waits too, so the consumer is made again", fresh: true, held: true, waiting: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var owner *Client
			var consumers *SessionConsumers
			options := answered(t, WithMaxPayloadCap(longListMaxPayload))
			if row.fresh {
				owner, consumers, _ = freshSessionConsumersOnStream(t)
				options = append(options, WithConsumerNames(consumernames.ModeFresh))
			} else {
				owner, consumers = sessionConsumersOnStream(t)
			}
			capped, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, options...)
			if err != nil {
				t.Fatalf("connect with a max payload of %d bytes: %v", longListMaxPayload, err)
			}
			t.Cleanup(capped.Close)
			consumers.ackWait = pastTheDeadline(t)
			capped.ackWait = consumers.ackWait

			ctx := testwait.Context(t)
			session := fmt.Sprintf("ses_long_list_%d", i)
			follows := []string{contracts.LegacyAgentSubject(session)}
			for issue := range longListFollows {
				follows = append(follows, fmt.Sprintf("notifications.dispatch.issue.LONG.LONG-%d.>", issue+1))
			}
			whole := slices.Sorted(slices.Values(SessionConsumerFilters(SessionOwnSubjects(session), follows)))
			withoutPrivate := slices.DeleteFunc(slices.Clone(whole), func(filter string) bool { return strings.HasPrefix(filter, contracts.PrivatePrefix) })
			requireFilters := func(reader *SessionConsumers, want []string, when string) {
				t.Helper()
				if got := slices.Sorted(slices.Values(consumerInfo(t, reader, session).Config.FilterSubjects)); !slices.Equal(got, want) {
					t.Fatalf("%s the consumer has %d filters, want these %d: %v", when, len(got), len(want), want)
				}
			}
			awaitWaiting := func(want int) {
				t.Helper()
				waitUntil(t, fmt.Sprintf("%d pull requests to wait", want), func() (bool, string) {
					waiting := consumerInfo(t, consumers, session).NumWaiting
					return waiting == want, fmt.Sprintf("NumWaiting %d", waiting)
				})
			}

			created, err := consumers.Ensure(ctx, session, follows, 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			if _, err := consumers.update(ctx, session, created.Name, consumerInfo(t, consumers, session), withoutPrivate); err != nil {
				t.Fatalf("give the consumer the filter without its private forms: %v", err)
			}
			first := publishStored(t, owner, follows[0], "first")
			pull := pullSessionNamed(t, consumers, session, created.Name)
			msg := requireNext(t, pull, first, "the message stored for the session")
			if row.held {
				waitForAckPending(t, consumers, session, 1)
			} else {
				if err := msg.Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
				waitForAckFloor(t, consumers, session, first)
			}
			pull.Stop()
			awaitWaiting(0)
			if row.waiting {
				pullSessionNamed(t, consumers, session, created.Name)
				awaitWaiting(1)
			}
			if err := capped.UpdateFilter(ctx, session, follows); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("control: an update to the whole filter under a max payload of %d bytes = %v, want ErrTooLarge", longListMaxPayload, err)
			}

			restart := capped.RestartAtFloor
			if row.unfollowed {
				restart = capped.RestartAtFloorDroppingUnfollowed
			}
			if row.createsFailed {
				faulted := errors.New("the create faulted")
				capped.SetCreateFault(func(string) error { return faulted })
				if start, err := restart(ctx, session, follows); !errors.Is(err, faulted) {
					t.Fatalf("control: a restart whose create faults = %+v, %v; want that fault", start, err)
				}
				capped.SetCreateFault(nil)
			}
			start, err := restart(ctx, session, follows)
			if err != nil || !errors.Is(start.FilterRefused, ErrTooLarge) {
				t.Fatalf("a restart whose filter is too large = %+v, %v; want it done, with the filter refused as too large", start, err)
			}
			if start.Created != row.waiting || start.CreatedAt.Equal(created.CreatedAt) == row.waiting {
				t.Fatalf("the restart = %+v, with the consumer created first at %s; want it made again %t", start, created.CreatedAt, row.waiting)
			}
			requireFilters(capped, withoutPrivate, "after the restart whose filter is too large")
			pull = pullSessionNamed(t, capped, session, start.Name, PullRequeued(start.Requeued))
			if row.held {
				if err := requireNext(t, pull, first, "the message that awaited an acknowledgement").Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
			}
			later := publishStored(t, owner, "notifications.dispatch.issue.LONG.LONG-7.comment.created", "later")
			if err := requireNext(t, pull, later, "a message of a follow stored after the restart").Ack(); err != nil {
				t.Fatalf("ack: %v", err)
			}
			pull.Stop()

			if start, err := consumers.RestartAtFloor(ctx, session, follows); err != nil || start.FilterRefused != nil {
				t.Fatalf("control: the same restart under the server's max payload = %+v, %v; want the filter taken", start, err)
			}
			requireFilters(consumers, whole, "after the restart whose filter fits")
		})
	}
}
