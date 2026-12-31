//go:build testhooks

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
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

// A session's first consumer was reserved, with its start, and is not made yet. A restart finds none, and
// the read of the session's record after that gets no answer, so the restart fails. The filter's correction
// after it gives the reservation up, and the consumer that is made next still begins at the saved start.
// Control: a create that forgets the saved start begins at the names' own, before an earlier message.
func TestAConsumerMadeAfterAFailedRecordReadBeginsAtTheSavedStart(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	owner, consumers, conn := namedConsumersThrough(t, uri, proxy.URL(), consumernames.ModeFresh)
	store, ctx := selectionStore(t, conn), testwait.Context(t)
	const session = "ses_open_first_create"
	filters := []string{contracts.LegacyAgentSubject(session)}
	publishStored(t, owner, filters[0], "before the saved start")
	first := publishStored(t, owner, filters[0], "first")
	op := &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another process", Candidate: consumernames.FreshName(SessionConsumerNamePrefix), ReservedAt: time.Now().Add(-time.Minute)}
	if _, err := store.Write(ctx, session, consumernames.Record{Start: first, Op: op}, 0); err != nil {
		t.Fatalf("reserve the first consumer: %v", err)
	}
	asked, cancel := context.WithCancel(ctx)
	defer cancel()
	var read *testnats.Withheld
	consumers.SetInfoFault(func(string) error {
		consumers.SetInfoFault(nil)
		read = proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers", session)
		go func() {
			select {
			case <-read.Held():
			case <-ctx.Done():
			}
			cancel()
		}()
		return nil
	})
	start, err := consumers.RestartAtFloor(asked, session, filters)
	if err == nil || read == nil || read.Requests() != 1 || ctx.Err() != nil {
		t.Fatalf("the plant did not take: RestartAtFloor = %+v, %v; want one read of the session's record with no answer", start, err)
	}
	read.Drop()
	if err := consumers.UpdateFilter(ctx, session, filters); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Errorf("the correction after the failed restart = %v, want %v", err, ErrSessionConsumerNotFound)
	}
	if record := selectionRecord(t, store, session); record.Op != nil || record.Start != first {
		t.Fatalf("the record after the correction = %+v, want no open operation and the saved start %d", record, first)
	}
	if start, err = consumers.Ensure(ctx, session, filters, 0); err != nil || !start.Created || start.StartSeq != first {
		t.Fatalf("Ensure = %+v, %v; want the consumer created at the saved start %d", start, err, first)
	}
	requireNext(t, pullSessionNamed(t, consumers, session, start.Name), first, "the message at the saved start")
}

// The named consumer is gone, and the restart reads the session's record once more to say whether the
// session has one. That read decides nothing else: the restart answers that it found none, also where
// another process made a consumer meanwhile and where the read gets no answer, and says in both that it
// is not settled. Controls: a restart that fails with that read, and one that goes on with the changed
// record and takes the other process's consumer, whose session can be working on a message.
func TestARestartsSecondReadOfTheRecordDecidesNothingButTheCount(t *testing.T) {
	t.Parallel()
	const (
		stands  = "the record stands"
		changed = "another process makes the consumer again meanwhile"
		unread  = "the read gets no answer"
	)
	for _, row := range []string{stands, changed, unread} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			proxy := testnats.StartProxy(t, uri)
			owner, consumers, conn := namedConsumersThrough(t, uri, proxy.URL(), consumernames.ModeFresh)
			selectionStore(t, conn)
			ctx := testwait.Context(t)
			const session = "ses_second_record_read"
			filters := []string{contracts.LegacyAgentSubject(session)}
			first, err := consumers.Ensure(ctx, session, filters, 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			if err := owner.JS().DeleteConsumer(Stream, first.Name); err != nil {
				t.Fatalf("delete the session's consumer: %v", err)
			}
			other, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithConsumerNames(consumernames.ModeFresh))...)
			if err != nil {
				t.Fatalf("connect the other process: %v", err)
			}
			t.Cleanup(other.Close)
			asked, cancel := context.WithCancel(ctx)
			defer cancel()
			consumers.SetInfoFault(func(string) error {
				consumers.SetInfoFault(nil)
				switch row {
				case changed:
					if made, err := other.Ensure(ctx, session, filters, 0); err != nil || !made.Created {
						t.Errorf("the plant did not take: the other process's consumer = %+v, %v", made, err)
					}
				case unread:
					read := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers", session)
					t.Cleanup(read.Release)
					go func() {
						select {
						case <-read.Held():
						case <-ctx.Done():
						}
						cancel()
					}()
				}
				return nil
			})
			start, err := consumers.RestartAtFloor(asked, session, filters)
			if !errors.Is(err, ErrSessionConsumerNotFound) || errors.Is(err, ErrSessionConsumerUnsettled) != (row != stands) || start.Name != "" {
				t.Errorf("the restart = %+v, %v; want no start and %v, not settled: %t", start, err, ErrSessionConsumerNotFound, row != stands)
			}
			if found := slices.ContainsFunc(start.Steps, func(step SessionConsumerStep) bool { return step.Kind == ConsumerMissing }); found != (row == stands) {
				t.Errorf("the restart's steps %+v say that it found none: %t, want %t", start.Steps, found, row == stands)
			}
			if (asked.Err() != nil) != (row == unread) {
				t.Errorf("the plant did not take: the restart's context ended: %v", asked.Err())
			}
		})
	}
}

// A single server that started again answers a consumer's first update with a copy from its own start:
// another creation time, the old settings, and the floor, the unconfirmed messages and the waiting
// requests of that moment. A restart goes on with what it read, also where that copy shows every setting
// that the update sent and lacks its mark alone. Controls: a restart that takes that answer for another
// consumer's, or that looks for no mark, names a wrong creation time and a lower floor.
func TestARestartAfterAServerStartGoesOnWithWhatItRead(t *testing.T) {
	t.Parallel()
	const (
		changes   = "the filter changes"
		awaits    = "a message is unconfirmed"
		sentAgain = "the filter is sent again, since an earlier update got no answer"
	)
	for _, row := range []string{changes, awaits, sentAgain} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			const config = "jetstream {}\n"
			unconfirmed := row == awaits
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
			asked, changed := filters, append(slices.Clone(filters), "notifications.team.added.>")
			switch row {
			case changes:
				asked = changed
			case awaits:
				consumers.ackWait += time.Second
			case sentAgain:
				consumers.setFilterUnanswered(created.Name, unansweredFilter{filters: changed})
			}
			if !unconfirmed {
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
// consumer once more. It starts after what the old consumer had confirmed, whatever the new one has: an
// older filter can have let the request pass a message before one that it confirmed, and that comes.
// Controls: the floor of an answer that names the new consumer, the first or the last one.
func TestARestartThatReplacesAConsumerMadeAgainStartsAfterTheFloorItReadFirst(t *testing.T) {
	t.Parallel()
	const (
		passed = "a message is passed between the two updates"
		older  = "a third process's older filter passes a message before the first update"
		lower  = "the new consumer has confirmed nothing"
	)
	for _, row := range []struct {
		name string
		mode consumernames.Mode
	}{
		{passed, consumernames.ModeFixed}, {older, consumernames.ModeFixed}, {lower, consumernames.ModeFixed},
		{passed, consumernames.ModeFresh}, {older, consumernames.ModeFresh}, {lower, consumernames.ModeFresh},
	} {
		t.Run(fmt.Sprintf("%s names, %s", row.mode, row.name), func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			proxy := testnats.StartProxy(t, uri)
			owner, consumers, conn := namedConsumersThrough(t, uri, proxy.URL(), row.mode)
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
			if row.name != older {
				made.FilterSubjects = append(slices.Clone(made.FilterSubjects), added)
			}
			if _, err := other.upsert(ctx, name, made, "create"); err != nil {
				t.Fatalf("make the consumer again on another process's behalf: %v", err)
			}
			if row.name != older {
				update.Release()
				testwait.Receive(t, "the restart to have put the messages back", between)
			}
			open := pullSessionNamed(t, other, session, name, PullRequeued(SessionConsumerMaxAckPending))
			if row.name != lower {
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
			update.Release()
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
				requireNext(t, again, seq, "each message after the ones that the old consumer had confirmed")
			}
		})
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

func TestARestartWaitsForASecondUpdateThatTakesTheServerThreeSeconds(t *testing.T) {
	t.Parallel()
	const session, took = "ses_slow_second_update", 3100 * time.Millisecond
	ctx := testwait.Context(t)
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	owner, consumers := sessionConsumersThrough(t, uri, relay.URL(), WithClock(fake))
	filters := []string{contracts.LegacyAgentSubject(session)}
	held := leaveOneUnconfirmed(t, owner, consumers, session, filters)

	holding, release := make(chan struct{}), make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	consumers.SetRequeueHold(func(ctx context.Context) error {
		relay.HoldNext(release)
		close(holding)
		return clock.Real().Sleep(ctx, requeueWait)
	})
	var start SessionConsumerStart
	ended := make(chan error, 1)
	go func() {
		var err error
		start, err = consumers.RestartAtFloor(ctx, session, filters)
		ended <- err
	}()
	testwait.Receive(t, "the server to answer the first update", holding)
	awaitSent(t, relay, 1, "the second update")
	if end, armed := fake.Now().Add(SessionConsumerCallTimeout), fake.Armed(); !slices.ContainsFunc(armed, end.Equal) {
		t.Fatalf("the second update's wait for its answer is not among the timers %v, want one at %v", armed, end)
	}
	fake.Advance(took)
	unhold()
	if err := testwait.Receive(t, "the restart to end once the server made its second update", ended); err != nil {
		t.Fatalf("the restart whose second update took the server %s = %v, want it done: each restart sends that update again, so the session would receive nothing", took, err)
	}
	consumers.SetRequeueHold(nil)
	if start.Created || !start.Redeliver || start.Requeued != 1 {
		t.Fatalf("the restart = %+v, want the consumer kept with its one message put back", start)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	requirePutBack(t, consumers, session, filters, start, held)
}

func TestARestartAfterOneWhoseFirstUpdateIsStillUnderWayPutsTheAckWaitBack(t *testing.T) {
	t.Parallel()
	const session = "ses_late_first_update"
	ctx := testwait.Context(t)
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	owner, consumers := sessionConsumersThrough(t, uri, relay.URL(), WithClock(fake))
	filters := []string{contracts.LegacyAgentSubject(session)}
	held := leaveOneUnconfirmed(t, owner, consumers, session, filters)

	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	relay.HoldNext(release)
	giveUpUpdate(t, fake, func() { awaitSent(t, relay, 1, "the first update") }, func(call context.Context) error {
		_, err := consumers.RestartAtFloor(call, session, filters)
		return err
	})
	requireAckWait(t, consumers, session, consumers.ackWait)

	land := sync.OnceFunc(func() {
		unhold()
		testwait.Until(t, "the held update to land", func() (time.Duration, bool) {
			wait := consumerInfo(t, consumers, session).Config.AckWait
			return wait, wait == requeueAckWait
		})
	})
	consumers.SetRequeueFault(func() bool {
		land()
		return false
	})
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || start.Created || !start.Redeliver || start.Requeued != 1 {
		t.Fatalf("the next restart = %+v, %v; want the consumer kept with its one message put back", start, err)
	}
	land()
	requireAckWait(t, consumers, session, consumers.ackWait)
	pull := requirePutBack(t, consumers, session, filters, start, held)
	if err := clock.Real().Sleep(ctx, requeueWait); err != nil {
		t.Fatalf("give the server the time in which a short ack wait delivers the message again: %v", err)
	}
	later := publishStored(t, owner, filters[0], "later")
	requireNext(t, pull, later, "the new message, with no second copy of the unconfirmed one before it")
}

// The server says that a consumer does not exist before it deletes the consumer's store. A create of the same
// name then takes over the stored positions, with the unconfirmed message as delivered. The answer to the delete
// comes after that, and the restart that sent the delete no longer listens for it.
func TestARestartWhoseConsumerAnEarlierDeleteRemovesMakesItAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_late_delete"
	ctx := testwait.Context(t)
	uri, name := testnats.URL(t), fixedName(t, session)
	deletes := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("DELETE", name))
	updates := testnats.StartUnansweredRelayOn(t, deletes.URL(), consumerAPI("CREATE", name))
	fake := clocktest.New(time.Now())
	owner, consumers := sessionConsumersThrough(t, uri, updates.URL(), WithClock(fake))
	filters := []string{contracts.LegacyAgentSubject(session)}
	held := leaveOneUnconfirmed(t, owner, consumers, session, filters)
	restart := func(call context.Context) error {
		_, err := consumers.RestartAtFloor(call, session, filters)
		return err
	}
	awaitRequests := func(what string, holds func(waiting int) bool) {
		t.Helper()
		waitUntil(t, what, func() (bool, string) {
			waiting := consumerInfo(t, consumers, session).NumWaiting
			return holds(waiting), fmt.Sprintf("NumWaiting %d", waiting)
		})
	}

	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	pull := pullSession(t, consumers, session)
	awaitRequests("a pull request to wait on the consumer", func(waiting int) bool { return waiting > 0 })
	deletes.HoldNext(release)
	giveUpUpdate(t, fake, func() { awaitSent(t, deletes, 1, "the delete of a consumer that a pull request waits on") }, restart)
	pull.Stop()
	awaitRequests("the stopped pull to leave no request", func(waiting int) bool { return waiting == 0 })
	updates.PassThenDrop(0, 1)
	giveUpUpdate(t, fake, func() { awaitSent(t, updates, 1, "the first update") }, restart)

	deleted := make(chan *nats.Msg, 1)
	if _, err := owner.Conn.ChanSubscribe(deletes.HeldReply(), deleted); err != nil {
		t.Fatalf("listen for the answer to the held delete: %v", err)
	}
	if err := owner.Conn.Flush(); err != nil {
		t.Fatalf("listen for the answer to the held delete: %v", err)
	}
	land := sync.OnceFunc(func() {
		unhold()
		answer := testwait.Receive(t, "the server's answer to the held delete", deleted)
		var outcome struct {
			Success bool `json:"success"`
		}
		if err := json.Unmarshal(answer.Data, &outcome); err != nil || !outcome.Success {
			t.Fatalf("the server's answer to the held delete = %s, %v; want a success", answer.Data, err)
		}
	})
	consumers.SetRequeueFault(func() bool {
		land()
		return false
	})
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	land()
	if err != nil || !start.Created || start.StartSeq > held {
		t.Fatalf("the restart under which the delete landed = %+v, %v; want the consumer made again at or before %d, the unconfirmed message", start, err, held)
	}
	requireNext(t, pullSession(t, consumers, session), held, "the message that awaited its ack when the delete was sent")
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerReadEndsWithItsBudgetWhileItsRepeatsAreStuckAtTheirPublish(t *testing.T) {
	r := newUnansweredRead(t, "ses_repeats_stuck", clocktest.New(time.Now()))
	r.relay.Arm(16)
	read := r.begin(t)
	awaitSent(t, r.relay, 1, "the first request")
	stuck, release := make(chan struct{}, 2), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	publish := func(context.Context) {
		stuck <- struct{}{}
		<-release
	}
	r.client.beforeConfirmedPublish.Store(&publish)
	moveTo(t, r.fake, r.start.Add(2*time.Second), "the first repeat")
	testwait.Receive(t, "the first repeat to be stuck at its publish", stuck)
	moveTo(t, r.fake, r.start.Add(3*time.Second), "the second repeat")
	testwait.Receive(t, "the second repeat to be stuck at its publish", stuck)
	moveTo(t, r.fake, r.start.Add(5*time.Second), "the budget's end")
	if info, err := read.await(t, "the read to end with its budget while both repeats are stuck"); info != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the read = %+v, %v; want deadline exceeded", info, err)
	}
	if open := len(openConsumerReadRepeats); open != 2 {
		t.Errorf("%d repeats are counted open while two are stuck, want 2", open)
	}
	free()
	untilNoRepeatIsOpen(t)
	r.requireLine(t, 3, false)
}

type madeAgainRig struct {
	uri       string
	owner     *Client
	consumers *SessionConsumers
	armed     atomic.Bool
	sends     atomic.Int32
	onSend    func()
}

func newMadeAgainRig(t *testing.T, mode consumernames.Mode) *madeAgainRig {
	t.Helper()
	r := &madeAgainRig{uri: testnats.URL(t)}
	r.owner = r.makeStream(t)
	if mode == consumernames.ModeFresh {
		conn := testnats.Connect(t, r.uri)
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	consumers, err := ConnectSessionConsumers([]string{r.uri}, 0, nil, answered(t, WithConsumerNames(mode), withBeforeRequestSend(func() {
		if r.armed.Load() && r.sends.Add(1) > 1 && r.armed.CompareAndSwap(true, false) {
			r.onSend()
		}
	}))...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	r.consumers = consumers
	return r
}

func (r *madeAgainRig) makeStream(t *testing.T) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{r.uri}, answered(t)...)
	if err != nil {
		t.Errorf("connect the stream's owner: %v", err)
		return r.owner
	}
	t.Cleanup(client.Close)
	return client
}

func (r *madeAgainRig) replaceStream(t *testing.T) {
	t.Helper()
	if err := r.owner.JS().DeleteStream(Stream); err != nil {
		t.Errorf("delete the stream: %v", err)
	}
	r.owner = r.makeStream(t)
}

func (r *madeAgainRig) onceBeforeCreate(do func()) {
	r.consumers.SetCreateFault(func(string) error {
		r.consumers.SetCreateFault(nil)
		do()
		return nil
	})
}

func (r *madeAgainRig) afterCreate(do func()) {
	r.onceBeforeCreate(func() {
		r.onSend = do
		r.armed.Store(true)
	})
}

func (r *madeAgainRig) restarts(ctx context.Context, session string, filters []string, between func()) (SessionConsumerStart, error) {
	start, err := r.consumers.RestartAtFloor(ctx, session, filters)
	if err != nil {
		return start, err
	}
	if between != nil {
		between()
	}
	return r.consumers.client.OnItsStream(ctx, start)
}

func (r *madeAgainRig) nameStream(t *testing.T, id string) {
	t.Helper()
	info, err := r.owner.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	named := info.Config
	named.Metadata = maps.Clone(info.Config.Metadata)
	delete(named.Metadata, StreamIDMetadataKey)
	if id != "" {
		named.Metadata[StreamIDMetadataKey] = id
	}
	if _, err := r.owner.JS().UpdateStream(&named); err != nil {
		t.Fatalf("name the stream %q: %v", id, err)
	}
}

func (r *madeAgainRig) awaiting(t *testing.T, session string, acked int) (name string, held uint64) {
	t.Helper()
	agent := contracts.LegacyAgentSubject(session)
	start, err := r.consumers.Ensure(testwait.Context(t), session, []string{agent}, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	pull := pullSessionNamed(t, r.consumers, session, start.Name)
	for range acked {
		publishStored(t, r.owner, agent, "acked")
		if err := next(t, pull).Ack(); err != nil {
			t.Fatalf("ack: %v", err)
		}
	}
	held = publishStored(t, r.owner, agent, "held")
	next(t, pull)
	pull.Stop()
	waitUntil(t, "the consumer to hold the last message alone", func() (bool, string) {
		info := consumerInfo(t, r.consumers, session)
		return info.NumAckPending == 1 && info.AckFloor.Stream == held-1, fmt.Sprintf("it holds %d past %d", info.NumAckPending, info.AckFloor.Stream)
	})
	r.leavePullWaiting(t, session, start.Name)
	return start.Name, held
}

// leavePullWaiting leaves one pull request waiting on the session's consumer, so that a restart
// with an unconfirmed message makes the consumer again. The owner's connection sends it, since the
// rig counts the requests that the consumers' own connection sends.
func (r *madeAgainRig) leavePullWaiting(t *testing.T, session, name string) {
	t.Helper()
	awaitWaiting(t, r.consumers, session, 0)
	inbox := r.owner.Conn.NewInbox()
	if _, err := r.owner.Conn.SubscribeSync(inbox); err != nil {
		t.Fatalf("subscribe the inbox of a pull that waits on %s: %v", name, err)
	}
	if err := r.owner.Conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+Stream+"."+name, inbox, fmt.Appendf(nil, `{"batch":1,"expires":%d}`, time.Hour)); err != nil {
		t.Fatalf("send a pull request that waits on %s: %v", name, err)
	}
	awaitWaiting(t, r.consumers, session, 1)
}

// A consumer is created by the stream's name, so a stream made again after a restart planned its
// consumer takes that consumer. The start then names that stream, with nothing that the old consumer
// had delivered, where it lies within it. The old consumer has confirmed a message there, so that its
// position and the new one differ. Past its end the start is refused, and the next restart begins
// at that stream's first message. A start that names no stream is refused too, as that of an adopted
// consumer is, whose create had no answer or left no record, and so is one that finds a stream with no
// identity. Controls: a stream that stands, a read of it that fails and a stream that is newer than the
// consumer leave the start as it is.
func TestARestartAnswersOnlyTheStreamItsConsumerStandsOn(t *testing.T) {
	t.Parallel()
	const (
		stands   = "the stream stands"
		unread   = "the read after the create fails"
		newer    = "the stream is made again after the create"
		within   = "the stream is made again before the create, and the start lies within it"
		past     = "the stream is made again before the create, and the start lies past its end"
		nameless = "the stream names no identity"
		renamed  = "the stream loses its identity after the create"
		adopted  = "the create's answer is lost, and its consumer is adopted"
		unnamed  = "the record of the created consumer is lost, and the next restart adopts it"
	)
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		rows := []string{stands, unread, newer, within, past, nameless, renamed}
		if mode == consumernames.ModeFresh {
			rows = append(rows, adopted, unnamed)
		}
		for _, row := range rows {
			t.Run(fmt.Sprintf("names %s, %s", mode, row), func(t *testing.T) {
				t.Parallel()
				r := newMadeAgainRig(t, mode)
				const session = "ses_made_again"
				agent := contracts.LegacyAgentSubject(session)
				filters, acked := []string{agent}, 0
				switch row {
				case within:
					acked = 1
				case past:
					acked = 3
				}
				_, held := r.awaiting(t, session, acked)
				planned := streamIDOf(t, r.consumers)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				var between func()
				want := error(nil)
				switch row {
				case unread:
					between = cancel
				case newer:
					between = func() { r.replaceStream(t) }
				case within:
					r.onceBeforeCreate(func() {
						r.replaceStream(t)
						if _, err := r.owner.JS().Publish(contracts.LegacyAgentSubject("ses_other"), []byte("first")); err != nil {
							t.Errorf("store the new stream's first message: %v", err)
						}
					})
				case past:
					want = ErrStreamUnconfirmed
					r.onceBeforeCreate(func() { r.replaceStream(t) })
				case nameless:
					want = ErrStreamUnconfirmed
					r.nameStream(t, "")
				case renamed:
					want = ErrNoStreamID
					between = func() { r.nameStream(t, "") }
				case unnamed:
					want = context.Canceled
					r.afterCreate(cancel)
				case adopted:
					want = ErrStreamUnconfirmed
					r.consumers.SetCreateFault(func(name string) error {
						r.consumers.SetCreateFault(nil)
						if _, err := r.consumers.upsert(ctx, name, r.consumers.freshConfig(name, session, held, SessionConsumerFilters(SessionOwnSubjects(session), filters)), "create"); err != nil {
							t.Errorf("create the candidate %s: %v", name, err)
						}
						return errors.New("the create's answer was lost")
					})
				}
				start, err := r.restarts(ctx, session, filters, between)
				if row == nameless || row == renamed {
					r.nameStream(t, planned)
				}
				now := streamIDOf(t, r.consumers)
				if (now != planned) != (row == newer || row == within || row == past) {
					t.Fatalf("the plant did not take: the stream is %s, and the restart planned on %s", now, planned)
				}
				if want == nil {
					named, delivered := planned, held
					if row == within {
						named, delivered = now, start.AckFloor
					}
					if err != nil || start.StreamID != named || !start.Created || !start.Redeliver || start.StartSeq != held || start.PriorSent != uint64(acked)+1 || start.PriorDelivered != delivered || start.Gap {
						t.Fatalf("the restart = %+v, %v; want a consumer created at %d on %s, after one that had sent %d messages, up to %d", start, err, held, named, acked+1, delivered)
					}
					if position := start.ExpiryPosition(); position.StreamID != named || position.Start != held || position.Floor != held-1 {
						t.Errorf("the relay judges expired mail from %+v, want the new consumer's start %d on %s", position, held, named)
					}
					return
				}
				if !errors.Is(err, want) || differ(start, SessionConsumerStart{}) {
					t.Fatalf("the restart = %+v, %v; want no start and %v", start, err, want)
				}
				if created := new(UnconfirmedCreateError); row != unnamed && (!errors.As(err, &created) || !created.Start.Created || !created.Start.Redeliver || created.Start.PriorSent != uint64(acked)+1) {
					t.Errorf("the restart's error is %#v, want the start of the consumer it created again, after one that had sent %d messages", err, acked+1)
				}
				if row == unnamed {
					if start, err = r.restarts(testwait.Context(t), session, filters, nil); !errors.Is(err, ErrStreamUnconfirmed) || differ(start, SessionConsumerStart{}) {
						t.Fatalf("the restart that adopts the consumer = %+v, %v; want no start and %v", start, err, ErrStreamUnconfirmed)
					}
				}
				first := held
				if row == past {
					if first = publishStored(t, r.owner, agent, "first"); first >= held {
						t.Fatalf("the plant did not take: the new stream's first message is %d, want one below the old start %d", first, held)
					}
				}
				if start, err = r.restarts(testwait.Context(t), session, filters, nil); err != nil || start.StreamID != now || start.StartSeq != first {
					t.Fatalf("the next restart = %+v, %v; want a start at %d on %s", start, err, first, now)
				}
			})
		}
	}
}

// A restart's create that succeeded leaves no start for a later one: where the stream is made again
// after the create, and takes the consumer with it, the old stream's position would pass over the
// new stream's first messages.
func TestACreatedConsumerLostWithItsStreamLeavesNoStartForTheNewStream(t *testing.T) {
	t.Parallel()
	const session, acked = "ses_made_again_after", 4
	r := newMadeAgainRig(t, consumernames.ModeFixed)
	agent := contracts.LegacyAgentSubject(session)
	_, held := r.awaiting(t, session, acked)
	ctx := testwait.Context(t)
	if start, err := r.restarts(ctx, session, []string{agent}, func() { r.replaceStream(t) }); err != nil || !start.Created {
		t.Fatalf("the restart = %+v, %v; want one that creates the consumer", start, err)
	}
	first := publishStored(t, r.owner, agent, "first")
	for range acked {
		publishStored(t, r.owner, agent, "later")
	}
	if first >= held {
		t.Fatalf("the plant did not take: the new stream's first message is %d, want one below the old start %d", first, held)
	}
	if start, err := r.consumers.RestartAtFloor(ctx, session, []string{agent}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("a restart with no consumer = %+v, %v; want ErrSessionConsumerNotFound, for the session's registration to make one", start, err)
	}
	start, err := r.consumers.Ensure(ctx, session, []string{agent}, 0)
	if err != nil || start.StartSeq != first {
		t.Fatalf("the registration's consumer = %+v, %v; want a start at the new stream's first message, %d", start, err, first)
	}
}

func TestOnlyARestartsCreateReadsTheStreamAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_stream_reads"
	r := newMadeAgainRig(t, consumernames.ModeFixed)
	agent := contracts.LegacyAgentSubject(session)
	watcher := testnats.Connect(t, r.uri)
	reads, err := watcher.SubscribeSync("$JS.API.STREAM.INFO." + Stream)
	if err != nil {
		t.Fatal(err)
	}
	stateReads := func() (states int) {
		t.Helper()
		if err := r.consumers.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		sent, _, err := reads.Pending()
		if err != nil {
			t.Fatal(err)
		}
		for range sent {
			read, err := reads.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(read.Data), `"subjects_filter"`) {
				states++
			}
		}
		return states
	}
	stateReads()
	during := func(call func()) int {
		t.Helper()
		call()
		return stateReads()
	}
	restart := func(created bool) func() {
		return func() {
			t.Helper()
			if start, err := r.restarts(testwait.Context(t), session, []string{agent}, nil); err != nil || start.Created != created {
				t.Fatalf("the restart = %+v, %v; want one that creates its consumer: %t", start, err, created)
			}
		}
	}
	registered := during(func() {
		if _, err := r.consumers.Ensure(testwait.Context(t), session, []string{agent}, 0); err != nil {
			t.Fatalf("ensure: %v", err)
		}
	})
	kept := during(restart(false))
	publishStored(t, r.owner, agent, "held")
	name, _ := SessionConsumerName(session)
	pull := pullSessionNamed(t, r.consumers, session, name)
	next(t, pull)
	pull.Stop()
	waitForAckPending(t, r.consumers, session, 1)
	r.leavePullWaiting(t, session, name)
	created := during(restart(true))
	if got, want := [3]int{registered, kept, created}, [3]int{1, 1, 4}; got != want {
		t.Errorf("a registration's create, a kept restart and a creating restart read the stream %v times, want %v", got, want)
	}
}
