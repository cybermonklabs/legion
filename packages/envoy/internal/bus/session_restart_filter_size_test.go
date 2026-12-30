package bus

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	longListSession    = "ses_long_list"
	longListMaxPayload = 14_000
	longListFollows    = 100
	longListTopic      = "notifications.dispatch.issue.LONG.LONG-7.comment.created"
)

type longListRig struct {
	owner     *Client
	consumers *SessionConsumers
	store     *consumernames.KVStore
}

func newLongListRig(t *testing.T, fresh bool) *longListRig {
	t.Helper()
	_, url := testnats.StartConfig(t, "max_payload: "+strconv.Itoa(longListMaxPayload)+"\njetstream {}\n", []string{"-js"}, true)
	owner, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	rig := &longListRig{owner: owner}
	options := answered(t)
	if fresh {
		options = append(options, WithConsumerNames(consumernames.ModeFresh))
	}
	if rig.consumers, err = ConnectSessionConsumers([]string{url}, 0, nil, options...); err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(rig.consumers.Close)
	rig.consumers.ackWait = pastTheDeadline(t)
	if fresh {
		conn := testnats.Connect(t, url)
		t.Cleanup(conn.Close)
		if rig.store, err = consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	return rig
}

func issueFollows(count int) []string {
	follows := []string{contracts.LegacyAgentSubject(longListSession)}
	for issue := range count {
		follows = append(follows, fmt.Sprintf("notifications.dispatch.issue.LONG.LONG-%d.>", issue+1))
	}
	return follows
}

func wholeFilters(follows []string) []string {
	return SessionConsumerFilters(SessionOwnSubjects(longListSession), follows)
}

func publicFilters(follows []string) []string {
	return slices.DeleteFunc(wholeFilters(follows), func(filter string) bool { return strings.HasPrefix(filter, contracts.PrivatePrefix) })
}

func (rig *longListRig) ensure(t *testing.T, follows []string) SessionConsumerStart {
	t.Helper()
	start, err := rig.consumers.Ensure(testwait.Context(t), longListSession, follows, 0)
	if err != nil {
		t.Fatalf("ensure a consumer on %d follows: %v", len(follows), err)
	}
	return start
}

func (rig *longListRig) requireFilters(t *testing.T, want []string, when string) {
	t.Helper()
	if got := consumerInfo(t, rig.consumers, longListSession).Config.FilterSubjects; !slices.Equal(got, want) {
		t.Fatalf("%s the consumer has %d filters, want these %d: %v", when, len(got), len(want), want)
	}
}

func (rig *longListRig) awaitWaiting(t *testing.T, want int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("%d pull requests to wait", want), func() (bool, string) {
		waiting := consumerInfo(t, rig.consumers, longListSession).NumWaiting
		return waiting == want, fmt.Sprintf("%d wait", waiting)
	})
}

func (rig *longListRig) endPull(t *testing.T, pull *SessionPull, pending int) {
	t.Helper()
	waitForAckPending(t, rig.consumers, longListSession, pending)
	pull.Stop()
	rig.awaitWaiting(t, 0)
	testnats.AwaitConsumerStored(t, rig.owner.Connection(), Stream, pull.name)
}

func (rig *longListRig) requireDelivers(t *testing.T, pull *SessionPull) {
	t.Helper()
	later := publishStored(t, rig.owner, longListTopic, "later")
	if err := requireNext(t, pull, later, "a public message of a follow, stored after the restart").Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	waitForAckFloor(t, rig.consumers, longListSession, later)
}

func requireFilterRefused(t *testing.T, start SessionConsumerStart, err error) {
	t.Helper()
	if err != nil || !errors.Is(start.FilterRefused, ErrTooLarge) {
		t.Fatalf("a restart whose whole filter is too large = %+v, %v; want it done, with that filter refused as too large", start, err)
	}
}

func TestARestartWhoseFilterIsTooLargeTakesThePublicSubjectsAloneAndDelivers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                        string
		held, waiting, createFailed bool
	}{
		{name: "nothing awaits an acknowledgement"},
		{name: "a message awaits an acknowledgement", held: true},
		{name: "a message awaits an acknowledgement and a pull request waits", held: true, waiting: true},
		{name: "a message awaits an acknowledgement, a pull request waits, and the create failed once", held: true, waiting: true, createFailed: true},
	} {
		for _, fresh := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, fresh names %t", row.name, fresh), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				rig := newLongListRig(t, fresh)
				short, long := issueFollows(10), issueFollows(longListFollows)
				created := rig.ensure(t, short)
				first := publishStored(t, rig.owner, longListTopic, "first")
				pull := pullSessionNamed(t, rig.consumers, longListSession, created.Name)
				msg := requireNext(t, pull, first, "the message stored first")
				if row.held {
					rig.endPull(t, pull, 1)
				} else {
					if err := msg.Ack(); err != nil {
						t.Fatalf("ack: %v", err)
					}
					waitForAckFloor(t, rig.consumers, longListSession, first)
					rig.endPull(t, pull, 0)
				}
				if row.waiting {
					pullSessionNamed(t, rig.consumers, longListSession, created.Name)
					rig.awaitWaiting(t, 1)
				}
				if err := rig.consumers.UpdateFilter(ctx, longListSession, long); !errors.Is(err, ErrTooLarge) {
					t.Fatalf("control: an update to the whole filter under a max payload of %d bytes = %v, want ErrTooLarge", longListMaxPayload, err)
				}

				if row.createFailed {
					faulted := errors.New("the create faulted")
					rig.consumers.SetCreateFault(func(string) error { return faulted })
					if start, err := rig.consumers.RestartAtFloor(ctx, longListSession, long); !errors.Is(err, faulted) {
						t.Fatalf("control: a restart whose create faults = %+v, %v; want that fault", start, err)
					}
					rig.consumers.SetCreateFault(nil)
				}
				start, err := rig.consumers.RestartAtFloor(ctx, longListSession, long)
				requireFilterRefused(t, start, err)
				if start.Created != row.held {
					t.Fatalf("the restart = %+v; want the consumer created again %t", start, row.held)
				}
				rig.requireFilters(t, publicFilters(long), "after the restart whose whole filter is too large")
				pull = pullSessionNamed(t, rig.consumers, longListSession, start.Name, PullRequeued(start.Requeued))
				if row.held {
					if err := requireNext(t, pull, first, "the message that awaited an acknowledgement").Ack(); err != nil {
						t.Fatalf("ack: %v", err)
					}
				}
				rig.requireDelivers(t, pull)
				rig.endPull(t, pull, 0)

				again, err := rig.consumers.RestartAtFloor(ctx, longListSession, long)
				requireFilterRefused(t, again, err)
				if again.Created || again.Name != start.Name || !again.CreatedAt.Equal(start.CreatedAt) {
					t.Fatalf("the same restart again = %+v; want the consumer %s, created at %s, kept", again, start.Name, start.CreatedAt)
				}
				if start, err := rig.consumers.RestartAtFloor(ctx, longListSession, short); err != nil || start.FilterRefused != nil {
					t.Fatalf("control: a restart on a list that fits = %+v, %v; want its filter taken", start, err)
				}
				rig.requireFilters(t, wholeFilters(short), "after the restart whose filter fits")
			})
		}
	}
}

func TestARestartWhoseFilterIsTooLargeDeliversNoMessageOutsideThePublicSubjectsAgain(t *testing.T) {
	t.Parallel()
	const private = "private.LONG." + longListTopic
	long := issueFollows(longListFollows)
	for _, row := range []struct {
		name, outside  string
		before         []string
		alreadyLimited bool
	}{
		{name: "on a topic removed from the list", outside: "notifications.dispatch.issue.OTHER.OTHER-1.comment.created",
			before: append(slices.Clone(long), "notifications.dispatch.issue.>")},
		{name: "on a private subject", outside: private, before: issueFollows(10)},
		{name: "on a private subject, of a consumer that has the public subjects alone", outside: private, before: issueFollows(10), alreadyLimited: true},
	} {
		for _, fresh := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, fresh names %t", row.name, fresh), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				rig := newLongListRig(t, fresh)
				created := rig.ensure(t, row.before)
				outside := publishStored(t, rig.owner, row.outside, "outside")
				followed := publishStored(t, rig.owner, longListTopic, "followed")
				pull := pullSessionNamed(t, rig.consumers, longListSession, created.Name, PullRequeued(2))
				requireNext(t, pull, outside, "control: the message that the next filter does not take")
				requireNext(t, pull, followed, "the public message of a follow")
				rig.endPull(t, pull, 2)
				if row.alreadyLimited {
					if _, err := rig.consumers.update(ctx, longListSession, created.Name, consumerInfo(t, rig.consumers, longListSession), publicFilters(long)); err != nil {
						t.Fatalf("give the consumer the public filters alone: %v", err)
					}
				}

				start, err := rig.consumers.RestartAtFloorDroppingUnfollowed(ctx, longListSession, long)
				requireFilterRefused(t, start, err)
				for restart := range 2 {
					rig.requireFilters(t, publicFilters(long), "after the restart whose whole filter is too large")
					pull := pullSessionNamed(t, rig.consumers, longListSession, start.Name, PullRequeued(start.Requeued))
					requireNext(t, pull, followed, fmt.Sprintf("after restart %d the message at %d, outside the filter, is not delivered again", restart+1, outside))
					rig.endPull(t, pull, 1)
					start, err = rig.consumers.RestartAtFloor(ctx, longListSession, long)
					requireFilterRefused(t, start, err)
				}
				pull = pullSessionNamed(t, rig.consumers, longListSession, start.Name, PullRequeued(start.Requeued))
				if err := requireNext(t, pull, followed, "the public message, once more").Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
				rig.requireDelivers(t, pull)
			})
		}
	}
}

func TestARestartWhosePublicFilterIsTooLargeLeavesTheConsumerAsItIs(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh names %t", fresh), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := newLongListRig(t, fresh)
			short := issueFollows(10)
			created := rig.ensure(t, short)
			first := publishStored(t, rig.owner, longListTopic, "first")
			pull := pullSessionNamed(t, rig.consumers, longListSession, created.Name)
			requireNext(t, pull, first, "the message stored first")
			rig.endPull(t, pull, 1)
			waiting := pullSessionNamed(t, rig.consumers, longListSession, created.Name)
			rig.awaitWaiting(t, 1)

			if start, err := rig.consumers.RestartAtFloor(ctx, longListSession, issueFollows(3*longListFollows)); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("a restart whose public filter is too large = %+v, %v; want ErrTooLarge", start, err)
			}
			if fresh {
				if record := selectionRecord(t, rig.store, longListSession); record.Op != nil {
					t.Fatalf("the refused restart left the operation %+v open in the record, want none", *record.Op)
				}
			}
			if info := consumerInfo(t, rig.consumers, longListSession); info.Name != created.Name || !info.Created.Equal(created.CreatedAt) {
				t.Fatalf("after the refused restart the consumer is %s, created at %s; want %s, created at %s", info.Name, info.Created, created.Name, created.CreatedAt)
			}
			rig.requireFilters(t, wholeFilters(short), "after the refused restart")
			later := publishStored(t, rig.owner, longListTopic, "later")
			requireNext(t, waiting, later, "a message stored after the refused restart")
		})
	}
}

func TestAnUpdateOfAConsumerIsWithinItsCreateItsNameAndTheRoomForIt(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh names %t", fresh), func(t *testing.T) {
			t.Parallel()
			rig := newLongListRig(t, fresh)
			follows := issueFollows(10)
			created := rig.ensure(t, follows)
			create := rig.consumers.fixedConfig(created.Name, math.MaxUint64, wholeFilters(follows))
			if fresh {
				create = rig.consumers.freshConfig(created.Name, longListSession, math.MaxUint64, wholeFilters(follows))
			}
			update, _ := rig.consumers.updated(consumerInfo(t, rig.consumers, longListSession).Config, wholeFilters(follows))
			update.OptStartSeq = math.MaxUint64
			update.Description = filterUpdateMark + strings.Repeat("A", 22)
			bytesOf := func(config jetstream.ConsumerConfig, action string) int64 {
				t.Helper()
				size, err := upsertBytes(config, action)
				if err != nil {
					t.Fatalf("encode the %s: %v", action, err)
				}
				return size
			}
			createBytes, updateBytes := bytesOf(create, "create"), bytesOf(update, "update")
			if most := createBytes + int64(len(created.Name)) + consumerUpdateRoom; updateBytes > most {
				t.Errorf("an update of the consumer takes %d bytes, want at most %d: its create's %d, its name's %d and the room of %d", updateBytes, most, createBytes, len(created.Name), consumerUpdateRoom)
			}
		})
	}
}
