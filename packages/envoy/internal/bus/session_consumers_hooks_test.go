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

	"github.com/nats-io/nats.go/jetstream"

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

// A session's first consumer was reserved, with its start, and is not made yet. A restart finds none and
// gets no answer to its second read of the record, so it fails. The filter's correction after it leaves
// the reservation alone, and the next restart makes the consumer at the saved start. Control: UpdateFilter
// in its place gives the reservation up.
func TestACorrectionAfterAFailedRestartLeavesAnOpenFirstCreate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		left bool
	}{
		{"the correction after a failed restart", true},
		{"control: a filter's update of its own", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hold := testnats.StartReplyHold(t, uri)
			owner, consumers, conn := sessionConsumersThrough(t, uri, hold.URL(), consumernames.ModeFresh)
			store, ctx := selectionStore(t, conn), testwait.Context(t)
			const session = "ses_open_first_create"
			filters := []string{contracts.LegacyAgentSubject(session)}
			first := publishStored(t, owner, filters[0], "first")
			op := &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another process", Candidate: consumernames.FreshName(SessionConsumerNamePrefix), ReservedAt: time.Now().Add(-time.Minute)}
			if _, err := store.Write(ctx, session, consumernames.Record{Start: first, Op: op}, 0); err != nil {
				t.Fatalf("reserve the first consumer: %v", err)
			}
			asked, cancel := context.WithCancel(ctx)
			defer cancel()
			reads := 0
			consumers.SetInfoFault(func(string) error {
				if reads++; reads == 1 {
					held := hold.Hold("$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers")
					go func() {
						select {
						case <-held.Withheld():
						case <-ctx.Done():
						}
						cancel()
					}()
				}
				return nil
			})
			start, err := consumers.RestartAtFloor(asked, session, filters)
			consumers.SetInfoFault(nil)
			hold.Release()
			if err == nil || reads != 1 || ctx.Err() != nil {
				t.Fatalf("the plant did not take: RestartAtFloor = %+v, %v after %d reads of the consumer, want no answer to the read of the record after the first", start, err, reads)
			}
			update := consumers.UpdateFilter
			if row.left {
				update = consumers.UpdateFilterLeavingOpen
			}
			if err := update(ctx, session, filters); errors.Is(err, consumernames.ErrOpen) != row.left {
				t.Errorf("the update of the filter = %v, want ErrOpen: %t", err, row.left)
			}
			record := selectionRecord(t, store, session)
			if left := record.Op != nil && record.Op.Candidate == op.Candidate && record.Start == first; left != row.left {
				t.Fatalf("the record after it = %+v, want the reservation from %d left: %t", record, first, row.left)
			}
			if !row.left {
				return
			}
			if start, err = consumers.RestartAtFloor(ctx, session, filters); err != nil || !start.Created || start.StartSeq != first {
				t.Fatalf("the next restart = %+v, %v; want the consumer created at the saved start %d", start, err, first)
			}
			requireNext(t, pullSessionNamed(t, consumers, session, start.Name), first, "the message at the saved start")
		})
	}
}

// A single server that started again answers a consumer's first update with a copy from its own start:
// another creation time, the old settings, and the floor, the unconfirmed messages and the waiting
// requests of that moment. A restart goes on with what it read. Control: a restart that takes that
// answer for another consumer's names a wrong creation time and a lower floor.
func TestARestartAfterAServerStartGoesOnWithWhatItRead(t *testing.T) {
	t.Parallel()
	for _, unconfirmed := range []bool{false, true} {
		t.Run(fmt.Sprintf("a message is unconfirmed: %t", unconfirmed), func(t *testing.T) {
			t.Parallel()
			const config = "jetstream {}\n"
			server, uri := testnats.StartConfig(t, config, []string{"-js"}, true)
			owner, consumers := sessionConsumersAt(t, uri)
			ctx := testwait.Context(t)
			const session = "ses_server_started_again"
			filters := []string{contracts.LegacyAgentSubject(session)}
			created, err := consumers.Ensure(ctx, session, filters, 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			first, second := publishStored(t, owner, filters[0], "first"), publishStored(t, owner, filters[0], "second")
			pull := pullSession(t, consumers, session)
			confirmed := []SessionMessage{requireNext(t, pull, first, "the first message stored for the session")}
			held := requireNext(t, pull, second, "the second message stored for the session")
			pull.Stop()
			waitForAckPending(t, consumers, session, 2)
			startAgain(t, server, config, owner, consumers.client)
			asked := append(slices.Clone(filters), "notifications.team.added.>")
			if unconfirmed {
				asked = filters
				consumers.ackWait += time.Second
			} else {
				confirmed = append(confirmed, held)
			}
			for _, msg := range confirmed {
				if err := msg.Ack(); err != nil {
					t.Fatalf("confirm message %d: %v", msg.StreamSeq, err)
				}
			}
			floor := confirmed[len(confirmed)-1].StreamSeq
			waitForAckFloor(t, consumers, session, floor)
			requests := func(waiting bool) {
				waitUntil(t, fmt.Sprintf("a pull request to wait: %t", waiting), func() (bool, string) {
					n := consumerInfo(t, consumers, session).NumWaiting
					return n > 0 == waiting, fmt.Sprintf("NumWaiting %d", n)
				})
			}
			var open *SessionPull
			waits := func() { open = pullSession(t, consumers, session); requests(true) }
			if !unconfirmed {
				waits()
			}
			updates := 0
			consumers.SetUpdateFault(func(string) error {
				if updates++; unconfirmed {
					waits()
				}
				return nil
			})
			start, err := consumers.RestartAtFloor(ctx, session, asked)
			consumers.SetUpdateFault(nil)
			if updates != 1 {
				t.Fatalf("the plant did not take: the restart updated its consumer's settings %d times, want once", updates)
			}
			if err != nil || start.Created != unconfirmed || start.StartSeq != floor+1 || !start.PriorCreated.Equal(created.CreatedAt) || foundSteps(start) != 1 {
				t.Fatalf("RestartAtFloor = %+v, %v; want a start at %d after the consumer created at %s, made again: %t", start, err, floor+1, created.CreatedAt, unconfirmed)
			}
			open.Stop()
			requests(false)
			later := publishStored(t, owner, filters[0], "later")
			again := pullSession(t, consumers, session)
			if unconfirmed {
				requireNext(t, again, second, "the unconfirmed message, and not the confirmed one before it")
			}
			requireNext(t, again, later, "the new message, and no confirmed one before it")
		})
	}
}

// A single server that starts again between a restart's two updates of AckWait answers the second from
// the time of its start, so with the short AckWait of the first and a creation time of its own. The
// restart does not take that for another consumer. Control: a restart that compares the creation time
// alone names that time.
func TestAServerStartBetweenARestartsUpdatesMakesNoOtherConsumer(t *testing.T) {
	t.Parallel()
	const config = "jetstream {}\n"
	server, uri := testnats.StartConfig(t, config, []string{"-js"}, true)
	owner, consumers := sessionConsumersAt(t, uri)
	ctx := testwait.Context(t)
	const session = "ses_server_started_between"
	filters := []string{contracts.LegacyAgentSubject(session)}
	created, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	consumers.SetRequeueHold(func(context.Context) error {
		startAgain(t, server, config, owner, consumers.client)
		return nil
	})
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	consumers.SetRequeueHold(nil)
	if err != nil || start.Created || !start.CreatedAt.Equal(created.CreatedAt) || !start.ExpiryPosition().Created.Equal(created.CreatedAt) || foundSteps(start) != 1 {
		t.Fatalf("RestartAtFloor = %+v, %v after %d reads; want the consumer created at %s kept, and no other found", start, err, foundSteps(start), created.CreatedAt)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
}

// Another process makes the session's consumer again, at the same start, after a restart has read the old
// one, and its pull request waits when the restart has put the messages back, so the restart makes the
// consumer once more. It starts after what either consumer had confirmed before the restart's own filter
// was on it: a message of a newer filter that the request then passed comes, and none that the old
// consumer had confirmed comes again. Controls: the last answer's floor, and the new consumer's floor alone.
func TestARestartThatReplacesAConsumerMadeAgainStartsAfterTheHigherFloor(t *testing.T) {
	t.Parallel()
	const (
		passed = "a message is passed between the two updates"
		lower  = "the new consumer has confirmed nothing"
	)
	for _, row := range []struct {
		name string
		mode consumernames.Mode
	}{
		{passed, consumernames.ModeFixed}, {lower, consumernames.ModeFixed},
		{passed, consumernames.ModeFresh}, {lower, consumernames.ModeFresh},
	} {
		t.Run(fmt.Sprintf("%s names, %s", row.mode, row.name), func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			proxy := testnats.StartProxy(t, uri)
			owner, consumers, conn := sessionConsumersThrough(t, uri, proxy.URL(), row.mode)
			if row.mode == consumernames.ModeFresh {
				selectionStore(t, conn)
			}
			other, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithConsumerNames(row.mode))...)
			if err != nil {
				t.Fatalf("connect another process's session consumers: %v", err)
			}
			t.Cleanup(other.Close)
			const session, added = "ses_made_again_and_replaced", "notifications.team.added.message"
			ctx, agent := testwait.Context(t), contracts.LegacyAgentSubject(session)
			filters := []string{agent}
			start, err := consumers.Ensure(ctx, session, filters, 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			name := start.Name
			confirmed, held := publishStored(t, owner, agent, "confirmed"), publishStored(t, owner, agent, "held")
			pull := pullSessionNamed(t, consumers, session, name)
			if err := requireNext(t, pull, confirmed, "the first message").Ack(); err != nil {
				t.Fatalf("confirm the first message: %v", err)
			}
			requireNext(t, pull, held, "the message left unconfirmed")
			pull.Stop()
			waitForAckFloor(t, other, session, confirmed)
			requests := func(waiting bool) {
				waitUntil(t, fmt.Sprintf("a pull request to wait: %t", waiting), func() (bool, string) {
					n := consumerInfo(t, other, session).NumWaiting
					return n > 0 == waiting, fmt.Sprintf("NumWaiting %d", n)
				})
			}
			requests(false)
			before := consumerInfo(t, other, session)

			between, goesOn := make(chan struct{}), make(chan struct{})
			goOn := sync.OnceFunc(func() { close(goesOn) })
			defer goOn()
			consumers.SetRequeueHold(func(ctx context.Context) error {
				consumers.SetRequeueHold(nil)
				close(between)
				select {
				case <-goesOn:
				case <-ctx.Done():
				}
				return nil
			})
			type restarted struct {
				start SessionConsumerStart
				err   error
			}
			ended := make(chan restarted, 1)
			update := proxy.Withhold(consumerAPI("CREATE", name), `"action":"update"`)
			go func() {
				start, err := consumers.RestartAtFloor(ctx, session, filters)
				ended <- restarted{start, err}
			}()
			testwait.Receive(t, "the restart to send its first update", update.Held())
			comes := []uint64{held}
			if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
				t.Fatalf("delete the consumer on another process's behalf: %v", err)
			}
			made := before.Config
			made.FilterSubjects = append(slices.Clone(made.FilterSubjects), added)
			if _, err := other.upsert(ctx, name, made, "create"); err != nil {
				t.Fatalf("make the consumer again on another process's behalf: %v", err)
			}
			update.Release()

			testwait.Receive(t, "the restart to have put the messages back", between)
			open := pullSessionNamed(t, other, session, name)
			if row.name == passed {
				comes = append(comes, publishStored(t, owner, added, "passed"), publishStored(t, owner, agent, "taken"), publishStored(t, owner, agent, "unconfirmed"))
				for seq := uint64(0); seq != comes[3]; {
					msg := next(t, open)
					if seq = msg.StreamSeq; seq != comes[3] {
						if err := msg.Ack(); err != nil {
							t.Fatalf("confirm message %d on another process's behalf: %v", seq, err)
						}
					}
				}
				waitForAckFloor(t, other, session, comes[2])
			}
			requests(true)
			goOn()
			end := testwait.Receive(t, "the restart to end", ended)
			open.Stop()
			if end.err != nil || !end.start.Created || end.start.StartSeq != confirmed+1 {
				t.Fatalf("RestartAtFloor = %+v, %v; want a consumer created at %d", end.start, end.err, confirmed+1)
			}
			if err := consumers.UpdateFilter(ctx, session, append(filters, added)); err != nil {
				t.Fatalf("put the newest filter on the consumer: %v", err)
			}
			again := pullSessionNamed(t, consumers, session, end.start.Name)
			for _, seq := range comes {
				requireNext(t, again, seq, "each message that neither consumer had confirmed before the restart's filter, and no other")
			}
		})
	}
}

// The floor that a restart starts a replacement after. An answer that names another creation time than the
// one read is live where it shows the settings of its update, and is else a copy from the server's start.
// Only the first such answer counts, and only where it is live and its floor is the higher one.
func TestAReplacementsFloorComesFromTheFirstAnswerThatNamesAnotherConsumer(t *testing.T) {
	t.Parallel()
	consumers := &SessionConsumers{ackWait: 30 * time.Second, maxAckPending: 8}
	filters := []string{"notifications.agent.ses_floor"}
	first := time.Now()
	const read, higher, last = 5, 7, 9
	answer := func(made time.Time, floor uint64, ackWait time.Duration, filters ...string) *jetstream.ConsumerInfo {
		info := &jetstream.ConsumerInfo{Created: made, AckFloor: jetstream.SequenceInfo{Consumer: 1, Stream: floor}}
		consumers.applySettings(&info.Config, filters)
		info.Config.AckWait = ackWait
		return info
	}
	short, full, newer := requeueAckWait, consumers.ackWait, append(slices.Clone(filters), "notifications.team.added.>")
	again, third := first.Add(time.Second), first.Add(2*time.Second)
	for _, row := range []struct {
		name                         string
		updated, shortened, restored *jetstream.ConsumerInfo
		want                         uint64
	}{
		{name: "each answer names the consumer that was read", shortened: answer(first, higher, short, filters...), restored: answer(first, last, full, filters...), want: read},
		{name: "the short update's answer names another, whose floor is higher", shortened: answer(again, higher, short, filters...), restored: answer(again, last, full, filters...), want: higher},
		{name: "the short update's answer names another, whose floor is lower", shortened: answer(again, 2, short, filters...), restored: answer(again, last, full, filters...), want: read},
		{name: "the filter's answer names another", updated: answer(again, higher, full, filters...), shortened: answer(again, last, short, filters...), restored: answer(again, last, full, filters...), want: higher},
		{name: "the last answer alone names another", shortened: answer(first, read, short, filters...), restored: answer(again, last, full, filters...), want: last},
		{name: "the short update's answer is a copy, and the last one is live", shortened: answer(again, higher, full, filters...), restored: answer(third, last, full, filters...), want: read},
		{name: "the short update's answer is a copy with another filter", shortened: answer(again, higher, short, newer...), restored: answer(third, last, full, filters...), want: read},
		{name: "the last answer is a copy from between the two updates", shortened: answer(first, read, short, filters...), restored: answer(again, last, short, filters...), want: read},
		{name: "the last update got no answer", shortened: answer(again, higher, short, filters...), want: higher},
	} {
		if floor := consumers.replacementFloor(*answer(first, read, full, filters...), filters, row.updated, row.shortened, row.restored); floor.Stream != row.want {
			t.Errorf("%s: the floor is %d, want %d", row.name, floor.Stream, row.want)
		}
	}
}

func startAgain(t *testing.T, server *testnats.Server, config string, clients ...*Client) {
	t.Helper()
	reconnects := make([]uint64, len(clients))
	for i, client := range clients {
		reconnects[i] = client.Connection().Stats().Reconnects
	}
	server.Restart(t, config)
	for i, client := range clients {
		waitUntil(t, "the client to come back to its server", func() (bool, string) {
			now := client.Connection()
			return now.IsConnected() && now.Stats().Reconnects > reconnects[i], now.Status().String()
		})
	}
}

func foundSteps(start SessionConsumerStart) int {
	reads := 0
	for _, step := range start.Steps {
		if step.Kind == ConsumerFound {
			reads++
		}
	}
	return reads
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
