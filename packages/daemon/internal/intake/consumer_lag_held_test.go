package intake

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	waitsAnHour = "wake-waiting"
	applies     = "wake-applied"
	alwaysFails = "wake-failing"
)

func wakesBySession(t *testing.T, calls *atomic.Int32) Handler {
	t.Helper()
	return handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		wake, ok := fact.(ListenerWake)
		if !ok {
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		calls.Add(1)
		switch wake.Session {
		case waitsAnHour:
			return Result{}, &RetryLater{After: time.Hour, Waiting: true, Err: errors.New("this wake waits an hour")}
		case alwaysFails:
			return Result{}, errAlwaysFails
		}
		return Result{}, nil
	})
}

// lagPool is a migrated pool where claims hold the sessions of the wakes that wait and that fail.
// A wake report whose handler fails and that no claim holds is dropped at once; these wakes must
// stay in the lag through their redeliveries.
func lagPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedClaimOf(t, pool, "CAPTURE-3", "architect", waitsAnHour)
	seedClaimOf(t, pool, "CAPTURE-3", "tester", alwaysFails)
	return pool
}

func publishLagWake(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, session string) *jetstream.RawStreamMsg {
	t.Helper()
	return storedMessage(t, stream, publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, session)).Sequence)
}

func storedMessage(t *testing.T, stream jetstream.Stream, seq uint64) *jetstream.RawStreamMsg {
	t.Helper()
	message, err := stream.GetMsg(testwait.Context(t), seq)
	if err != nil {
		t.Fatalf("read message %d back: %v", seq, err)
	}
	return message
}

func specRedeliveringOnlyWhatIsNaked() ConsumerSpec {
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = time.Hour
	return spec
}

func openLagConsumers(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, spec ConsumerSpec) *Consumers {
	t.Helper()
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return consumers
}

func heldSequences(p *consumerProgress) []uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(maps.Keys(p.held))
}

func awaitHeld(t *testing.T, p *consumerProgress, what string, want ...uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s, which leaves %v held", what, want), func() ([]uint64, bool) {
		held := heldSequences(p)
		return held, slices.Equal(held, want)
	})
}

func awaitLeft(t *testing.T, stream jetstream.Stream, consumer string, n uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server counts %d messages waiting for %s", n, consumer), func() (uint64, bool) {
		info := consumerInfo(t, stream, consumer)
		left := info.NumPending + uint64(info.NumAckPending)
		return left, left == n
	})
}

func wakeProgress(t *testing.T, consumers *Consumers) *consumerProgress {
	t.Helper()
	return laneNamed(t, consumers, wakeConsumerName(consumers.spec.Project)).progress
}

func wakeLag(t *testing.T, consumers *Consumers) ConsumerLag {
	t.Helper()
	return lagNamed(t, consumers.Lag(testwait.Context(t)), wakeConsumerName(consumers.spec.Project))
}

func wantOldest(t *testing.T, got ConsumerLag, waiting uint64, oldest *jetstream.RawStreamMsg, when string) {
	t.Helper()
	if got.Waiting != waiting || !got.OldestAt.Equal(oldest.Time) || got.OldestAt.Location() != time.UTC || got.Unavailable != "" {
		t.Fatalf("%s %s = %+v, want %d waiting, the oldest message %d, stored at %s", got.Name, when, got, waiting, oldest.Sequence, oldest.Time)
	}
}

func wantOldestUnknown(t *testing.T, got ConsumerLag, waiting uint64, when string) {
	t.Helper()
	if got.Waiting != waiting || !got.OldestAt.IsZero() || got.OldestAge != 0 || got.Unavailable != OldestNotHeld {
		t.Fatalf("%s %s = %+v, want %d waiting, no age, and %q", got.Name, when, got, waiting, OldestNotHeld)
	}
}

func TestTheLagGivesTheOldestMessageTheDaemonHoldsThroughItsRedeliveries(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	consumers := openLagConsumers(t, js, lagPool(t), specRedeliveringOnlyWhatIsNaked())
	publish(t, js, unrelatedLagSubject, []byte(`{}`))
	failing := publishLagWake(t, js, stream, alwaysFails)
	waiting := publishLagWake(t, js, stream, waitsAnHour)
	var calls atomic.Int32
	stop := runConsumers(t, consumers, wakesBySession(t, &calls))
	defer stop()
	testwait.Eventually(t, "the failing wake delivered three times beside the one that waits", func() bool { return calls.Load() >= 4 })
	reads := watchMessageReads(t, js.Conn())

	wantOldest(t, wakeLag(t, consumers), 2, failing, "with two messages naked")
	if held := heldSequences(wakeProgress(t, consumers)); !slices.Equal(held, []uint64{failing.Sequence, waiting.Sequence}) {
		t.Errorf("the record after the redeliveries holds %v, want each message once, %d and %d", held, failing.Sequence, waiting.Sequence)
	}
	if sent := reads.taken(t); len(sent) != 0 {
		t.Errorf("the lag with every waiting message held sent the message reads %+v, want none", sent)
	}
}

func TestAKeptWakeUpdatesLastHandledAtWhenItsHandoffIsAcknowledged(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	pool := migratedPool(t)
	createWrites(t, pool)
	spec := specRedeliveringOnlyWhatIsNaked()
	handoffs := make(chan func(error), 1)
	spec.HandoffIssue = func(_ context.Context, hint IssueHint, complete func(error)) bool {
		if hint.Issue != "CAPTURE-208" || !hint.Reload {
			t.Errorf("kept wake handoff = %+v, want a reload of CAPTURE-208", hint)
		}
		handoffs <- complete
		return true
	}
	consumers := openLagConsumers(t, js, pool, spec)
	t.Cleanup(consumers.Close)
	runConsumers(t, consumers, factMarks())

	envelope := envelopeJSON(t, "kept-role-wake", "envoy", fmt.Sprintf(`{"kind":%q,"role":"legion-capture-capture-208-implementer","kept":true,"at":%d}`,
		ListenerWakeRole, spec.Clock.Now().UnixMilli()))
	wake := publish(t, js, legionWakeSubject, envelope)
	complete := testwait.Receive(t, "the kept wake to reach the issue worker", handoffs)
	if lag := wakeLag(t, consumers); !lag.LastHandledAt.IsZero() || lag.Waiting != 1 {
		t.Fatalf("before the handoff callback, LastHandledAt = %s and waiting = %d, want zero time and one waiting", lag.LastHandledAt, lag.Waiting)
	}

	complete(nil)
	assertAcknowledgedThrough(t, stream, wakeConsumerName(spec.Project), wake)
	held := heldSequences(wakeProgress(t, consumers))
	if got := wakeLag(t, consumers).LastHandledAt; got.IsZero() {
		t.Fatal("LastHandledAt is still zero after the handoff callback acknowledged the wake")
	}
	if len(held) != 0 {
		t.Fatalf("after the handoff callback, held sequences = %v, want none", held)
	}
}

func TestEveryEndOfAMessageTakesItOutOfTheLag(t *testing.T) {
	t.Parallel()
	ignored := func(t *testing.T) []byte {
		return envelopeJSON(t, "ignored-wake", "envoy", `{"kind":"unrecognized-wake","at":1}`)
	}
	wake := func(session string) func(*testing.T) []byte {
		return func(t *testing.T) []byte { return nativeWakeEnvelope(t, session) }
	}
	for _, row := range []struct {
		name     string
		messages []func(*testing.T) []byte
		calls    int32
	}{
		{name: "acknowledged once it applied", messages: []func(*testing.T) []byte{wake(applies)}, calls: 1},
		{name: "acknowledged as a second copy", messages: []func(*testing.T) []byte{wake(applies), wake(applies)}, calls: 1},
		{name: "acknowledged as no fact", messages: []func(*testing.T) []byte{ignored}, calls: 0},
		{name: "terminated as undecodable", messages: []func(*testing.T) []byte{func(*testing.T) []byte { return []byte(`{`) }}, calls: 0},
		{name: "terminated at the give-up", messages: []func(*testing.T) []byte{wake(alwaysFails)}, calls: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			js, stream := testJetStream(t)
			spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
			spec.AckWait = time.Hour
			consumers := openLagConsumers(t, js, lagPool(t), spec)
			waiting := publishLagWake(t, js, stream, waitsAnHour)
			for _, message := range row.messages {
				publish(t, js, legionWakeSubject, message(t))
			}
			awaitWaiting(t, stream, wakeConsumerName(spec.Project), 1+uint64(len(row.messages)))
			var calls atomic.Int32
			stop := runConsumers(t, consumers, wakesBySession(t, &calls))
			defer stop()
			awaitLeft(t, stream, wakeConsumerName(spec.Project), 1)
			awaitHeld(t, wakeProgress(t, consumers), "the message "+row.name, waiting.Sequence)
			if got := calls.Load(); got != row.calls+1 {
				t.Fatalf("control: the handler ran %d times, want %d and once for the message that waits", got, row.calls)
			}
			wantOldest(t, wakeLag(t, consumers), 1, waiting, "with the other message "+row.name)
		})
	}
}

func TestAnAckTheServerDoesNotGetLeavesTheMessageInTheLag(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
	}{
		{name: "lost on its way"},
		{name: "refused by the connection", err: errors.New("nats: connection closed")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			js, stream := testJetStream(t)
			spec := specRedeliveringOnlyWhatIsNaked()
			consumers := openLagConsumers(t, js, lagPool(t), spec)
			acks, redelivered := make(chan jetstream.Msg, 2), make(chan struct{})
			release := sync.OnceFunc(func() { close(redelivered) })
			wake := wakeConsumerName(spec.Project)
			consumers.replaceLane(wake, standInAcks{Consumer: laneNamed(t, consumers, wake).consumer, ack: func(message jetstream.Msg) error {
				metadata, err := message.Metadata()
				if err != nil {
					return err
				}
				acks <- message
				if metadata.NumDelivered == 1 {
					return row.err
				}
				<-redelivered
				return message.Ack()
			}})
			publish(t, js, unrelatedLagSubject, []byte(`{}`))
			sent := publishLagWake(t, js, stream, applies)
			var calls atomic.Int32
			stop := runConsumers(t, consumers, wakesBySession(t, &calls))
			defer stop()
			defer release()

			first := testwait.Receive(t, "the first ack", acks)
			later := publishLagWake(t, js, stream, waitsAnHour)
			if row.err == nil {
				awaitHeld(t, wakeProgress(t, consumers), "the ack that seemed sent, and a later message's nak", later.Sequence)
				wantOldestUnknown(t, wakeLag(t, consumers), 2, "with an ack lost")
			} else {
				awaitHeld(t, wakeProgress(t, consumers), "the refused ack, and a later message's nak", sent.Sequence, later.Sequence)
				wantOldest(t, wakeLag(t, consumers), 2, sent, "with an ack refused")
			}

			if err := first.Nak(); err != nil {
				t.Fatalf("ask for the message again: %v", err)
			}
			testwait.Receive(t, "the ack of the redelivery", acks)
			wantOldest(t, wakeLag(t, consumers), 2, sent, "with the message delivered again")
			release()
			awaitLeft(t, stream, wake, 1)
			awaitHeld(t, wakeProgress(t, consumers), "the ack that the server got", later.Sequence)
			wantOldest(t, wakeLag(t, consumers), 1, later, "with the redelivery acknowledged")
		})
	}
}

func TestTheLagDropsAMessageAnotherProcessSettled(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	consumers := openLagConsumers(t, js, lagPool(t), consumerSpec(&lockedBuffer{}))
	shared := publishLagWake(t, js, stream, alwaysFails)
	var calls atomic.Int32
	stop := runConsumers(t, consumers, wakesBySession(t, &calls))
	testwait.Eventually(t, "the wake naked", func() bool { return calls.Load() >= 1 })
	stop()
	awaitHeld(t, wakeProgress(t, consumers), "the nak", shared.Sequence)

	another, err := stream.Consumer(ctx, wakeConsumerName(consumers.spec.Project))
	if err != nil {
		t.Fatalf("take the durable as another process: %v", err)
	}
	message, err := another.Next(jetstream.FetchMaxWait(testwait.Remaining(t)))
	if err != nil {
		t.Fatalf("take the message as another process: %v", err)
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatalf("acknowledge the message as another process: %v", err)
	}
	next := publishLagWake(t, js, stream, applies)
	awaitWaiting(t, stream, wakeConsumerName(consumers.spec.Project), 1)
	wantOldest(t, wakeLag(t, consumers), 1, next, "after another process settled the message this one naked")
	if held := heldSequences(wakeProgress(t, consumers)); len(held) != 0 {
		t.Errorf("the record holds %v, want nothing: the server's ack floor is past it", held)
	}
}

func TestTheLagAfterARestartIsExactOrNotKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		othersBefore  bool
		othersDeleted bool
	}{
		{name: "the consumer's own message follows the ack floor"},
		{name: "another subject's message follows the ack floor", othersBefore: true},
		{name: "the message after the ack floor is gone", othersBefore: true, othersDeleted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			js, stream := testJetStream(t)
			pool := lagPool(t)
			before := openLagConsumers(t, js, pool, specRedeliveringOnlyWhatIsNaked())
			if row.othersBefore {
				publish(t, js, unrelatedLagSubject, []byte(`{}`))
			}
			unseen := publishLagWake(t, js, stream, waitsAnHour)
			var calls atomic.Int32
			stop := runConsumers(t, before, wakesBySession(t, &calls))
			awaitHeld(t, wakeProgress(t, before), "the nak before the restart", unseen.Sequence)
			testwait.Eventually(t, "the wake naked", func() bool { return calls.Load() == 1 })
			stop()
			if row.othersDeleted {
				if err := stream.DeleteMsg(testwait.Context(t), unseen.Sequence-1); err != nil {
					t.Fatalf("delete the message after the ack floor: %v", err)
				}
			}

			after := openLagConsumers(t, js, pool, specRedeliveringOnlyWhatIsNaked())
			stop = runConsumers(t, after, wakesBySession(t, &calls))
			defer stop()
			held := publishLagWake(t, js, stream, waitsAnHour)
			testwait.Eventually(t, "the second wake naked", func() bool { return calls.Load() == 2 })
			awaitHeld(t, wakeProgress(t, after), "the nak after the restart", held.Sequence)
			if info := consumerInfo(t, stream, wakeConsumerName(after.spec.Project)); info.NumAckPending != 2 {
				t.Fatalf("control: the server counts %d messages unacknowledged, want the one of before the restart and the one of after", info.NumAckPending)
			}
			if got := wakeLag(t, after); row.othersBefore {
				wantOldestUnknown(t, got, 2, "after a restart, where "+row.name)
			} else {
				wantOldest(t, got, 2, unseen, "after a restart, where "+row.name)
			}
		})
	}
}

func TestTheOldestUnsettledMessageFollowsTheAckFloorWhateverTheOrderOfTheAcks(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	consumers := openLagConsumers(t, js, migratedPool(t), consumerSpec(&lockedBuffer{}))
	dispatch := dispatchConsumerName(consumers.spec.Project)
	another, err := stream.UpdateConsumer(ctx, func() jetstream.ConsumerConfig {
		config := consumerInfo(t, stream, dispatch).Config
		config.AckWait = time.Hour
		return config
	}())
	if err != nil {
		t.Fatalf("lengthen the consumer's ack window: %v", err)
	}
	var stored []*jetstream.RawStreamMsg
	for _, subject := range []string{
		"notifications.dispatch.issue.CAPTURE-1.issue.created",
		"notifications.dispatch.issue.CAPTURE-2.issue.updated",
		projectEventSubject(consumers.spec.Project, "project.updated"),
		"notifications.dispatch.issue.CAPTURE-3.issue.closed",
		projectEventSubject(consumers.spec.Project, "project.access_changed"),
	} {
		if len(stored) > 0 {
			publish(t, js, unrelatedLagSubject, []byte(`{}`))
		}
		if !filtersTake(another.CachedInfo().Config.FilterSubjects, subject) {
			t.Fatalf("control: no filter of %q takes %s", another.CachedInfo().Config.FilterSubjects, subject)
		}
		stored = append(stored, storedMessage(t, stream, publish(t, js, subject, []byte(`{}`)).Sequence))
	}
	batch, err := another.Fetch(len(stored), jetstream.FetchMaxWait(testwait.Remaining(t)))
	if err != nil {
		t.Fatalf("take the messages as the process before: %v", err)
	}
	var messages []jetstream.Msg
	for message := range batch.Messages() {
		messages = append(messages, message)
	}
	if len(messages) != len(stored) {
		t.Fatalf("control: the server delivered %d messages, want %d", len(messages), len(stored))
	}
	oldest, waiting := 0, uint64(len(stored))
	settled := map[int]bool{}
	for _, i := range []int{2, 1, 0, 4} {
		wantOldest(t, lagNamed(t, consumers.Lag(ctx), dispatch), waiting, stored[oldest], fmt.Sprintf("with the messages %v settled", slices.Sorted(maps.Keys(settled))))
		if err := messages[i].DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge message %d: %v", i, err)
		}
		settled[i] = true
		waiting--
		for settled[oldest] {
			oldest++
		}
	}
	wantOldest(t, lagNamed(t, consumers.Lag(ctx), dispatch), 1, stored[3], "with one message left")
}

func TestTheOldestWaitingMessageIsReadOnlyWhereTheRecordCannotTell(t *testing.T) {
	t.Parallel()
	const floor, delivered = 4, 10
	storedAt := func(seq uint64) time.Time { return time.Unix(int64(seq), 0).UTC() }
	for _, row := range []struct {
		name       string
		held       []uint64
		ackPending int
		want       uint64
		read       bool
	}{
		{name: "every unacknowledged message is held", held: []uint64{8, 6}, ackPending: 2, want: 6},
		{name: "the held one follows the ack floor", held: []uint64{floor + 1}, ackPending: 3, want: floor + 1},
		{name: "one unacknowledged message is not held", held: []uint64{8}, ackPending: 2, want: floor + 1, read: true},
		{name: "a message delivered after the count stands for none of it", held: []uint64{8, 11}, ackPending: 2, want: floor + 1, read: true},
		{name: "a message delivered after the count is the oldest", held: []uint64{11}, ackPending: 0, want: 11},
		{name: "nothing is held", ackPending: 0, want: floor + 1, read: true},
		{name: "only what the server has settled is held", held: []uint64{3, floor}, ackPending: 0, want: floor + 1, read: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var read []uint64
			consumers := &Consumers{spec: ConsumerSpec{Clock: clock.Real()}, messages: standInMessages{get: func(_ context.Context, seq uint64) (*nats.RawStreamMsg, error) {
				read = append(read, seq)
				return &nats.RawStreamMsg{Subject: "a.b", Sequence: seq, Time: storedAt(seq)}, nil
			}}}
			progress := newConsumerProgress("the consumer")
			for _, seq := range row.held {
				progress.hold(&jetstream.MsgMetadata{Sequence: jetstream.SequencePair{Stream: seq}, Timestamp: storedAt(seq)})
			}
			got, err := consumers.oldestWaiting(context.Background(), progress, &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{FilterSubject: "a.>"},
				AckFloor: jetstream.SequenceInfo{Stream: floor}, Delivered: jetstream.SequenceInfo{Stream: delivered}, NumAckPending: row.ackPending})
			if err != nil || !got.Equal(storedAt(row.want)) {
				t.Errorf("oldestWaiting = %s, %v; want message %d's time, %s", got, err, row.want, storedAt(row.want))
			}
			if want := []uint64{floor + 1}; row.read && !slices.Equal(read, want) || !row.read && len(read) != 0 {
				t.Errorf("oldestWaiting read the messages %v, want a read of %v: %t", read, want, row.read)
			}
		})
	}
}

func TestAFilterTakesTheSubjectsTheServersFilterTakes(t *testing.T) {
	t.Parallel()
	filters := append(dispatchConsumerConfig(ConsumerSpec{Project: "CAPTURE"}, nil).FilterSubjects,
		legionWakeSubject, ">", "a", "a.*", "a.*.c", "*.b", "a.b.>", "a.*.>")
	subjects := []string{"a", "b", "a.b", "a.c", "a.b.c", "a.b.d", "a.b.c.d", "ab", legionWakeSubject, legionWakeSubject + ".more", unrelatedLagSubject,
		"notifications.dispatch.issue", "notifications.dispatch.issue.CAPTURE-3.issue.updated",
		"notifications.dispatch.project.CAPTURE.project.updated", "notifications.dispatch.project.CAPTURE.project.access_changed",
		"notifications.dispatch.project.OTHER.project.updated", "private.CAPTURE.notifications.dispatch.issue.CAPTURE-3.issue.updated"}
	taken := 0
	for _, filter := range filters {
		for _, subject := range subjects {
			want := filtersTake([]string{filter}, subject)
			if want {
				taken++
			}
			if got := filterTakes(filter, subject); got != want {
				t.Errorf("filterTakes(%q, %q) = %t, and the server's filter says %t", filter, subject, got, want)
			}
		}
	}
	if taken == 0 {
		t.Fatal("control: no filter takes any subject")
	}
}

func filtersTake(filters []string, subject string) bool {
	return slices.ContainsFunc(filters, func(filter string) bool { return server.SubjectMatchesFilter(subject, filter) })
}

type standInMessages struct {
	nats.JetStreamContext
	get func(context.Context, uint64) (*nats.RawStreamMsg, error)
}

func (s standInMessages) GetMsg(_ string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return s.get(opts[0].(nats.ContextOpt), seq)
}

type standInAcks struct {
	jetstream.Consumer
	ack func(jetstream.Msg) error
}

func (c standInAcks) Consume(handle jetstream.MessageHandler, opts ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	return c.Consumer.Consume(func(message jetstream.Msg) { handle(standInAck{Msg: message, ack: c.ack}) }, opts...)
}

type standInAck struct {
	jetstream.Msg
	ack func(jetstream.Msg) error
}

func (m standInAck) Ack() error { return m.ack(m.Msg) }
