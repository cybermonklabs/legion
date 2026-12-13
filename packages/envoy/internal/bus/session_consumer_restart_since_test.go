package bus

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of the rewind rule (SetRewind): a write of a session consumer's filter that gives it
// subjects the rule answers a time for never leaves the consumer past a message stored at or after
// that time. Each consumer follows its session's agent subject, and the write adds sinceGained, a
// subject whose messages the consumer passed over while its filter left it out. sinceDropped is a
// subject a consumer of a row follows and the write takes out of its filter.
const (
	sinceGained   = "notifications.github.o.r.>"
	sinceOnGained = "notifications.github.o.r.push"
	sinceDropped  = "notifications.team.since-dropped"
)

// storedAt is when the stream stored the message at seq on subject, on the server's clock.
func storedAt(t *testing.T, owner *Client, subject string, seq uint64) time.Time {
	t.Helper()
	stored, err := owner.NextStoredMessage(context.Background(), subject, seq)
	if err != nil || stored.Sequence != seq {
		t.Fatalf("read message %d on %s: %+v, %v", seq, subject, stored, err)
	}
	return stored.Time
}

// passOver has session's consumer, on its agent subject alone, pass over two messages stored on
// sinceGained: the pull hands over and acks the agent message stored after them, so the consumer
// moves past both. It returns the sequences of the two passed over and of the delivered one.
func passOver(t *testing.T, owner *Client, consumers *SessionConsumers, session string) (first, second, delivered uint64) {
	t.Helper()
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	first = publishStored(t, owner, sinceOnGained, "first passed over")
	second = publishStored(t, owner, sinceOnGained, "second passed over")
	delivered = publishStored(t, owner, agent, "delivered")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != delivered {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, delivered)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, delivered)
	info, err := consumers.Info(context.Background(), session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Delivered.Stream < second {
		t.Fatalf("UNKNOWN: the consumer's delivered stream sequence is %d, below %d: it has not passed the messages on %s over, so the row tests nothing", info.Delivered.Stream, second, sinceGained)
	}
	return first, second, delivered
}

// rewindCall is one question a write asked the rewind rule (rewindAt), with the start of the
// restart it reported, if any.
type rewindCall struct {
	session       string
	current, next []string
	restarted     *SessionConsumerStart
}

// rewindAt sets consumers' rewind rule to answer when for every write it is asked of, and returns
// what each write asked it and reported.
func rewindAt(consumers *SessionConsumers, when time.Time) *[]rewindCall {
	calls := &[]rewindCall{}
	consumers.SetRewind(func(sessionID string, current, next []string) (SessionRewind, bool) {
		*calls = append(*calls, rewindCall{session: sessionID, current: current, next: next})
		call := len(*calls) - 1
		return SessionRewind{Since: when, Restarted: func(start SessionConsumerStart) { (*calls)[call].restarted = &start }}, true
	})
	return calls
}

// targetOf is the filters subjects reduce to for session's consumer (sessionConsumerTarget).
func targetOf(t *testing.T, session string, subjects ...string) []string {
	t.Helper()
	_, filters, err := sessionConsumerTarget(session, subjects)
	if err != nil {
		t.Fatalf("target: %v", err)
	}
	return filters
}

// A filter update that gains a subject the rule answers a time for creates the consumer again at
// the first sequence the stream stored at or after that time, with the new filter: it delivers the
// messages on the gained subject it passed over before the update, in stream order, and then the
// message after them it had delivered and the session acked, once more. The rule is asked once,
// with the filters the consumer carried and the ones the update sets, and is told the start.
func TestRestartSinceStartsAtTheFirstMessageStoredSinceItsTime(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_first"
	agent := contracts.LegacyAgentSubject(session)
	first, second, delivered := passOver(t, owner, consumers, session)
	before, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, first))
	if err := consumers.UpdateFilter(ctx, session, []string{agent, sinceGained}); err != nil {
		t.Fatalf("update filter: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("the rule was asked %d times, want once", len(*calls))
	}
	call := (*calls)[0]
	if call.session != session || !slices.Equal(call.current, before.Config.FilterSubjects) || !slices.Equal(call.next, targetOf(t, session, agent, sinceGained)) {
		t.Fatalf("the rule was asked %+v, want %s with the filters the consumer carried, %v, and the ones the update sets", call, session, before.Config.FilterSubjects)
	}
	want := SessionConsumerStart{Name: fixedName(t, session), Created: true, StartSeq: first, StreamID: streamIDOf(t, consumers), AckFloor: first - 1}
	if call.restarted == nil || *call.restarted != want {
		t.Fatalf("the rule was told the restart %+v, want %+v", call.restarted, want)
	}
	after, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info after the update: %v", err)
	}
	if after.Created.Equal(before.Created) || after.Config.OptStartSeq != first {
		t.Fatalf("after the update the consumer was created at %s starting at %d, want it created again at %d", after.Created, after.Config.OptStartSeq, first)
	}
	pull := pullSession(t, consumers, session)
	for _, want := range []uint64{first, second, delivered} {
		if msg := next(t, pull); msg.StreamSeq != want {
			t.Fatalf("after the restart got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, pull, 300*time.Millisecond)
}

// An Ensure of an existing consumer whose filter gains a subject the rule answers a time for never
// starts it above the sequence after its ack floor: a message the consumer delivered before that
// time and the session never acknowledged is delivered again first, then the message it passed
// over, then the one after it, which the session acked. Ensure answers the start it created the
// consumer at, with Updated beside Created, since it found the consumer and changed it.
func TestEnsureRestartsAtTheRewindTimeNoHigherThanTheAckFloor(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_floor"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, agent, "held")
	passed := publishStored(t, owner, sinceOnGained, "passed over")
	later := publishStored(t, owner, agent, "later")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != held {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, held)
	}
	if msg := next(t, pull); msg.StreamSeq != later {
		t.Fatalf("second message = %d, want %d", msg.StreamSeq, later)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	waitForStoredState(t, owner, session)

	rewindAt(consumers, storedAt(t, owner, sinceOnGained, passed))
	start, err := consumers.Ensure(ctx, session, []string{agent, sinceGained}, later+1)
	if err != nil {
		t.Fatalf("ensure with the gained subject: %v", err)
	}
	if start != (SessionConsumerStart{Name: fixedName(t, session), Created: true, Updated: true, StartSeq: held, StreamID: streamIDOf(t, consumers), AckFloor: held - 1}) {
		t.Fatalf("Ensure gaining a subject at the time of message %d with message %d unacked = %+v, want the consumer created again at %d, the sequence after its floor", passed, held, start, held)
	}
	again := pullSession(t, consumers, session)
	for _, want := range []uint64{held, passed, later} {
		if msg := next(t, again); msg.StreamSeq != want {
			t.Fatalf("after the restart got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, again, 300*time.Millisecond)
}

// A filter update the rule answers a time for restarts the consumer at the first message the
// stream stored from that time on, even where the consumer's info says it has examined nothing
// from that message on: nats-server v2.15.1 reports the delivered stream sequence from the
// consumer's stored state, so a consumer that a pull request had look, find nothing on its
// filters and step past the one message stored meanwhile reads as one that never looked
// (SetRewind), and an update in place would leave it past the message for good. The pull here
// asks after the message is stored, as a session relay's pull can, so the server may have the
// consumer step past it; whether it did or not, the update creates the consumer again at that
// message, the rule is told of that restart, and the consumer delivers the message once.
func TestRestartSinceRestartsAConsumerWhoseInfoSaysItExaminedNothingStoredSinceItsTime(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_stepped"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	unseen := publishStored(t, owner, sinceOnGained, "stored since")
	looked := pullSession(t, consumers, session)
	testwait.Eventually(t, "the pull request to wait at the consumer", func() bool {
		info, err := consumers.Info(ctx, session)
		return err == nil && info.NumWaiting > 0
	})
	looked.Stop()
	before, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if before.Delivered.Stream >= unseen {
		t.Fatalf("UNKNOWN: the consumer's info says it examined up to %d, at or past %d, so the row does not test an info that says it examined nothing", before.Delivered.Stream, unseen)
	}

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, unseen))
	if err := consumers.UpdateFilter(ctx, session, []string{agent, sinceGained}); err != nil {
		t.Fatalf("update filter: %v", err)
	}
	want := SessionConsumerStart{Name: fixedName(t, session), Created: true, StartSeq: unseen, StreamID: streamIDOf(t, consumers), AckFloor: unseen - 1}
	if len(*calls) != 1 || (*calls)[0].restarted == nil || *(*calls)[0].restarted != want {
		t.Fatalf("the rule was asked %d times and told %+v, want once and of the restart %+v", len(*calls), *calls, want)
	}
	after, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info after the update: %v", err)
	}
	if after.Created.Equal(before.Created) || after.Config.OptStartSeq != unseen {
		t.Fatalf("after the update the consumer was created at %s starting at %d, want it created again at %d", after.Created, after.Config.OptStartSeq, unseen)
	}
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != unseen || msg.Delivered != 1 {
		t.Fatalf("after the update got seq %d delivery %d, want seq %d delivery 1", msg.StreamSeq, msg.Delivered, unseen)
	}
	requireNoMessage(t, pull, 300*time.Millisecond)
}

// A filter update the rule answers a time for keeps a consumer where the stream holds nothing
// stored from that time on, read before the update and again after it (storedSinceKeep): no
// create is sent and the consumer's creation time stays, its filters change in place, the rule is
// told of no restart, and the consumer delivers once a message stored on the gained subject after
// the update, and nothing stored before its own start.
func TestRestartSinceKeepsAConsumerWhereNothingIsStoredSinceItsTime(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_kept"
	agent := contracts.LegacyAgentSubject(session)
	earlier := publishStored(t, owner, sinceOnGained, "stored before the time")
	if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	before, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, earlier).Add(time.Nanosecond))
	consumers.SetCreateFault(func(consumer string) error {
		t.Errorf("the update created consumer %s", consumer)
		return errors.New("no create expected")
	})
	err = consumers.UpdateFilter(ctx, session, []string{agent, sinceGained})
	consumers.SetCreateFault(nil)
	if err != nil {
		t.Fatalf("update filter: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0].restarted != nil {
		t.Fatalf("the rule was asked %d times and told %+v, want once and of no restart", len(*calls), *calls)
	}
	after, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info after the update: %v", err)
	}
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer was created again at %s, want the one created at %s kept", after.Created, before.Created)
	}
	if got, want := slices.Sorted(slices.Values(after.Config.FilterSubjects)), targetOf(t, session, agent, sinceGained); !slices.Equal(got, want) {
		t.Fatalf("the kept consumer filters on %v, want %v", got, want)
	}
	later := publishStored(t, owner, sinceOnGained, "stored after the update")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != later || msg.Delivered != 1 {
		t.Fatalf("after the update got seq %d delivery %d, want seq %d delivery 1", msg.StreamSeq, msg.Delivered, later)
	}
	requireNoMessage(t, pull, 300*time.Millisecond)
}

// A write the rule answers none for keeps the consumer that passed messages over, changes its
// filters in place, and delivers none of the messages it passed over. A write that changes no
// filter asks the rule nothing.
func TestRestartSinceAnsweredNoneUpdatesTheFilterInPlace(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_none"
	agent := contracts.LegacyAgentSubject(session)
	passOver(t, owner, consumers, session)
	before, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}

	asked := 0
	consumers.SetRewind(func(string, []string, []string) (SessionRewind, bool) {
		asked++
		return SessionRewind{}, false
	})
	consumers.SetCreateFault(func(consumer string) error {
		t.Errorf("the write created consumer %s", consumer)
		return errors.New("no create expected")
	})
	start, err := consumers.Ensure(ctx, session, []string{agent, sinceGained}, 0)
	if err != nil || start.Created || !start.Updated || start.StartSeq != before.Config.OptStartSeq {
		t.Fatalf("Ensure the rule answers none for = %+v, %v; want the consumer updated in place, starting at %d", start, err, before.Config.OptStartSeq)
	}
	if _, err := consumers.Ensure(ctx, session, []string{agent, sinceGained}, 0); err != nil {
		t.Fatalf("ensure again: %v", err)
	}
	consumers.SetCreateFault(nil)
	if asked != 1 {
		t.Fatalf("the rule was asked %d times, want once: by the write that changed the filter alone", asked)
	}
	after, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info after the writes: %v", err)
	}
	if got, want := slices.Sorted(slices.Values(after.Config.FilterSubjects)), targetOf(t, session, agent, sinceGained); !after.Created.Equal(before.Created) || !slices.Equal(got, want) {
		t.Fatalf("the consumer after the writes was created at %s and filters on %v, want the one created at %s kept, filtering on %v", after.Created, got, before.Created, want)
	}
	pull := pullSession(t, consumers, session)
	requireNoMessage(t, pull, 300*time.Millisecond)
}

// A restart under the rule whose create fails after its delete leaves its start pending, as a
// restart at the floor does: the next Ensure creates the consumer at that start, below the one it
// is given, so the session still gets the messages stored from the rule's time on.
func TestRestartSinceWhoseCreateFailedLeavesItsStartPending(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_pending"
	agent := contracts.LegacyAgentSubject(session)
	first, second, delivered := passOver(t, owner, consumers, session)
	waitForStoredState(t, owner, session)

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, first))
	refused := errors.New("the test refuses the create")
	consumers.SetCreateFault(func(string) error { return refused })
	err := consumers.UpdateFilter(ctx, session, []string{agent, sinceGained})
	consumers.SetCreateFault(nil)
	if !errors.Is(err, refused) {
		t.Fatalf("an update whose restart's create was refused = %v, want the refusal", err)
	}
	if len(*calls) != 1 || (*calls)[0].restarted != nil {
		t.Fatalf("the rule was asked %d times and told %+v, want once and of no restart", len(*calls), *calls)
	}
	if _, err := consumers.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("info after the refused create = %v, want ErrSessionConsumerNotFound", err)
	}

	start, err := consumers.Ensure(ctx, session, []string{agent, sinceGained}, delivered+1)
	if err != nil {
		t.Fatalf("ensure after the refused create: %v", err)
	}
	if !start.Created || start.StartSeq != first {
		t.Fatalf("Ensure after the refused create = %+v, want the consumer created at the pending start %d", start, first)
	}
	pull := pullSession(t, consumers, session)
	for _, want := range []uint64{first, second, delivered} {
		if msg := next(t, pull); msg.StreamSeq != want {
			t.Fatalf("after the create got seq %d, want %d", msg.StreamSeq, want)
		}
	}
}

// A restart at the floor whose filter gains a subject the rule answers a time for neither keeps a
// consumer with nothing awaiting an ack that passed messages over, as it keeps one otherwise, nor
// creates it again above the first message stored from that time on: it delivers the messages it
// passed over, then the one after them it had delivered and the session acked, once more.
func TestRestartAtFloorStartsNoLaterThanTheRewindTime(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_relay"
	agent := contracts.LegacyAgentSubject(session)
	first, second, delivered := passOver(t, owner, consumers, session)
	waitForStoredState(t, owner, session)

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, first))
	start, err := consumers.RestartAtFloor(ctx, session, []string{agent, sinceGained})
	if err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	want := SessionConsumerStart{Name: fixedName(t, session), Created: true, StartSeq: first, StreamID: streamIDOf(t, consumers), AckFloor: first - 1}
	if start != want {
		t.Fatalf("RestartAtFloor gaining a subject at the time of message %d with everything acked through %d = %+v, want the consumer created again at %d", first, delivered, start, first)
	}
	if len(*calls) != 1 || (*calls)[0].restarted == nil || *(*calls)[0].restarted != want {
		t.Fatalf("the rule was asked %d times and told %+v, want once and of the restart", len(*calls), *calls)
	}
	pull := pullSession(t, consumers, session)
	for _, want := range []uint64{first, second, delivered} {
		if msg := next(t, pull); msg.StreamSeq != want {
			t.Fatalf("after the restart got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, pull, 300*time.Millisecond)
}

// A restart at the floor whose delete lands and whose create fails leaves the sequence after the
// floor pending, past the messages the consumer passed over on a subject its filter lacked. The
// next Ensure, whose filter gains that subject, asks the rule with the filters the deleted
// consumer carried and the ones it sets, and creates the consumer at the first message stored from
// the rule's time on, below the pending start: it delivers the two messages passed over, the one
// after them the session acked, and the one it was handed and never acked, and the rule is told
// of that create.
func TestACreateAtAPendingStartThatGainsAFilterStartsNoLaterThanTheRewindTime(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_pending_gain"
	name, _ := SessionConsumerName(session)
	agent := contracts.LegacyAgentSubject(session)
	first, second, delivered := passOver(t, owner, consumers, session)
	unacked := publishStored(t, owner, agent, "handed over and never acked")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != unacked {
		t.Fatalf("the message handed over = %d, want %d", msg.StreamSeq, unacked)
	}
	pull.Stop()
	before := waitForAckPending(t, consumers, session, 1)
	waitForStoredState(t, owner, session)

	refused := errors.New("the test refuses the create")
	consumers.SetCreateFault(func(string) error { return refused })
	_, err := consumers.RestartAtFloor(ctx, session, []string{agent})
	consumers.SetCreateFault(nil)
	if !errors.Is(err, refused) {
		t.Fatalf("a restart whose create was refused = %v, want the refusal", err)
	}
	if pending, ok := consumers.pendingStart(name); !ok || pending.seq != unacked {
		t.Fatalf("UNKNOWN: the restart left the pending start %d (%t), not %d, the sequence after the floor: the row tests nothing", pending.seq, ok, unacked)
	}

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, first))
	start, err := consumers.Ensure(ctx, session, []string{agent, sinceGained}, unacked+1)
	if err != nil {
		t.Fatalf("ensure after the refused create: %v", err)
	}
	if !start.Created || start.StartSeq != first {
		t.Fatalf("Ensure at the pending start %d gaining %s = %+v, want the consumer created at %d, the first message stored from the rule's time on", unacked, sinceGained, start, first)
	}
	if len(*calls) != 1 {
		t.Fatalf("the rule was asked %d times, want once, by the create", len(*calls))
	}
	if call := (*calls)[0]; !slices.Equal(call.current, before.Config.FilterSubjects) || !slices.Equal(call.next, targetOf(t, session, agent, sinceGained)) || call.restarted == nil || *call.restarted != start {
		t.Fatalf("the rule was asked %+v, want the filters the deleted consumer carried, %v, and the ones the create sets, and told of the create %+v", call, before.Config.FilterSubjects, start)
	}
	again := pullSession(t, consumers, session)
	for _, want := range []uint64{first, second, delivered, unacked} {
		if msg := next(t, again); msg.StreamSeq != want {
			t.Fatalf("after the create got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, again, 300*time.Millisecond)
}

// A restart at the floor whose delete lands and whose create fails leaves the sequence after the
// floor pending, past the messages the consumer passed over on a subject its filter lacked. The
// next RestartAtFloor finds the consumer missing, and its filter gains that subject: it asks the
// rule with the filters the deleted consumer carried and the ones it sets, and creates the
// consumer at the first message stored from the rule's time on, below the pending start
// (pendingRewind). It delivers the two messages passed over, the one after them the session
// acked, and the one it was handed and never acked, and the rule is told of that create.
func TestARestartAtFloorOfAMissingConsumerThatGainsAFilterStartsNoLaterThanTheRewindTime(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_pending_restart"
	name, _ := SessionConsumerName(session)
	agent := contracts.LegacyAgentSubject(session)
	first, second, delivered := passOver(t, owner, consumers, session)
	unacked := publishStored(t, owner, agent, "handed over and never acked")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != unacked {
		t.Fatalf("the message handed over = %d, want %d", msg.StreamSeq, unacked)
	}
	pull.Stop()
	before := waitForAckPending(t, consumers, session, 1)
	waitForStoredState(t, owner, session)

	refused := errors.New("the test refuses the create")
	consumers.SetCreateFault(func(string) error { return refused })
	_, err := consumers.RestartAtFloor(ctx, session, []string{agent})
	consumers.SetCreateFault(nil)
	if !errors.Is(err, refused) {
		t.Fatalf("a restart whose create was refused = %v, want the refusal", err)
	}
	if _, err := consumers.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("UNKNOWN: info after the refused create = %v, not ErrSessionConsumerNotFound: the restart's delete did not land, so the row tests nothing", err)
	}
	if pending, ok := consumers.pendingStart(name); !ok || pending.seq != unacked {
		t.Fatalf("UNKNOWN: the restart left the pending start %d (%t), not %d, the sequence after the floor: the row tests nothing", pending.seq, ok, unacked)
	}

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, first))
	start, err := consumers.RestartAtFloor(ctx, session, []string{agent, sinceGained})
	if err != nil {
		t.Fatalf("restart at floor of the missing consumer: %v", err)
	}
	if !start.Created || start.StartSeq != first {
		t.Fatalf("RestartAtFloor at the pending start %d gaining %s = %+v, want the consumer created at %d, the first message stored from the rule's time on", unacked, sinceGained, start, first)
	}
	if len(*calls) != 1 {
		t.Fatalf("the rule was asked %d times, want once, by the create", len(*calls))
	}
	if call := (*calls)[0]; !slices.Equal(call.current, before.Config.FilterSubjects) || !slices.Equal(call.next, targetOf(t, session, agent, sinceGained)) || call.restarted == nil || *call.restarted != start {
		t.Fatalf("the rule was asked %+v, want the filters the deleted consumer carried, %v, and the ones the create sets, and told of the create %+v", call, before.Config.FilterSubjects, start)
	}
	again := pullSession(t, consumers, session)
	for _, want := range []uint64{first, second, delivered, unacked} {
		if msg := next(t, again); msg.StreamSeq != want {
			t.Fatalf("after the create got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, again, 300*time.Millisecond)
}

// A write under the rule that starts the consumer below the sequence after its ack floor, and whose
// filter drops a subject, counts as passed over only the messages on that subject after the floor:
// the session acknowledged every one up to it already. The consumer follows its agent subject and
// sinceDropped, on which it was handed one message the session acked and holds a second it was
// never handed; the rule answers the acked message's time, and the write drops sinceDropped for
// sinceGained. The consumer is created again at the acked message, and the narrowed hook hears one
// message passed over on sinceDropped, the one never handed over.
func TestARewindBelowTheFloorCountsNoAcknowledgedMessageAsPassedOver(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_since_counted"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(ctx, session, []string{agent, sinceDropped}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	acked := publishStored(t, owner, sinceDropped, "handed over and acked")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != acked {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, acked)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, acked)
	never := publishStored(t, owner, sinceDropped, "never handed over")
	waitForStoredState(t, owner, session)

	var heard []map[string]uint64
	consumers.SetNarrowed(func(sessionID string, passedOver map[string]uint64, _ bool) {
		if sessionID == session {
			heard = append(heard, passedOver)
		}
	})
	calls := rewindAt(consumers, storedAt(t, owner, sinceDropped, acked))
	if err := consumers.UpdateFilter(ctx, session, []string{agent, sinceGained}); err != nil {
		t.Fatalf("update filter: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0].restarted == nil || (*calls)[0].restarted.StartSeq != acked {
		t.Fatalf("UNKNOWN: the rule was asked %d times and told %+v, not once of a restart at %d, below the floor: the row tests nothing", len(*calls), *calls, acked)
	}
	if want := map[string]uint64{sinceDropped: 1}; len(heard) != 1 || !maps.Equal(heard[0], want) {
		t.Fatalf("the narrowed hook heard %v, want once %v: message %d, never handed over, and not message %d, which the session acked", heard, want, never, acked)
	}
}

// A write under the rule that changes a consumer's filters in place, because the stream held
// nothing stored from the rule's time on when it began, and whose second read of the stream
// fails, returns that read's error and restarts nothing: no start but a message's own brings back
// one the consumer passed over, and the sequence after its ack floor, which the floor moves past
// every message the consumer skipped, would not. The second read fails here because the write's
// context ends once the update has landed, in the narrowed hook, which hears the update drop
// sinceDropped with a message on it. The consumer keeps its creation and the update's filters, no
// delete of it is sent, and no start is left pending.
func TestAKeepWhoseSecondStreamReadFailsReturnsTheReadsError(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const session = "ses_since_unread"
	name, _ := SessionConsumerName(session)
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent, sinceDropped}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	publishStored(t, owner, sinceDropped, "never handed over")
	before, err := consumers.Info(context.Background(), session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumers.SetNarrowed(func(string, map[string]uint64, bool) { cancel() })
	var deletes int
	consumers.SetDeleteSendFault(func(consumer string) error {
		if consumer != name {
			return nil
		}
		deletes++
		return errors.New("the test refuses the delete")
	})
	calls := rewindAt(consumers, time.Now().Add(time.Hour))
	err = consumers.UpdateFilter(ctx, session, []string{agent, sinceGained})
	consumers.SetDeleteSendFault(nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("an update whose second read of the stream failed = %v, want that read's error", err)
	}
	if len(*calls) != 1 || (*calls)[0].restarted != nil {
		t.Fatalf("the rule was asked %d times and told %+v, want once and of no restart", len(*calls), *calls)
	}
	if deletes != 0 {
		t.Fatalf("the update sent %d deletes of the consumer, want none", deletes)
	}
	if pending, ok := consumers.pendingStart(name); ok {
		t.Fatalf("the update left the pending start %d, want none", pending.seq)
	}
	after, err := consumers.Info(context.Background(), session)
	if err != nil {
		t.Fatalf("info after the update: %v", err)
	}
	if got, want := slices.Sorted(slices.Values(after.Config.FilterSubjects)), targetOf(t, session, agent, sinceGained); !after.Created.Equal(before.Created) || !slices.Equal(got, want) {
		t.Fatalf("the consumer after the update was created at %s and filters on %v, want the one created at %s kept, filtering on %v", after.Created, got, before.Created, want)
	}
}

// A write under the rule that changed the consumer's filters in place and whose second read of the
// stream failed leaves a consumer that may have passed over a message on what it gained: here one
// stored on sinceGained after the write's first read and before its change landed, which the
// consumer passed over by handing out a message on its old filters after it (the window the
// stored-during-update rows hold open, in the delete of the consumer that counts what the change
// passes over). The second read fails because the write's context ends once the change has landed,
// in the narrowed hook, which hears the change drop sinceDropped with a message on it. The write
// returns that read's error; the retried write, which finds the change's filters on the consumer
// already, asks the rule against the filters the consumer carried before the failed write and
// restarts it at the message, which the session then gets first. A write after the retry asks the
// rule nothing more: the retry completed, so the consumer's own filters are what the rule weighs.
func TestARetriedWriteAfterAFailedSecondReadRestartsAtTheMessagePassedOver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) error
	}{
		{"update_filter", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) error {
			return consumers.UpdateFilter(ctx, session, filters)
		}},
		{"restart_at_floor", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) error {
			_, err := consumers.RestartAtFloor(ctx, session, filters)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			session := "ses_since_retry_" + row.name
			agent := contracts.LegacyAgentSubject(session)
			if _, err := consumers.Ensure(context.Background(), session, []string{agent, sinceDropped}, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			publishStored(t, owner, sinceDropped, "on the subject the write drops")
			calls := rewindAt(consumers, time.Now())

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var cut sync.Once
			consumers.SetNarrowed(func(string, map[string]uint64, bool) { cut.Do(cancel) })
			var window sync.Once
			var unseen uint64
			consumers.SetDeleteSendFault(func(consumer string) error {
				if !strings.HasPrefix(consumer, passedOverConsumerPrefix) {
					return nil
				}
				window.Do(func() {
					unseen = publishStored(t, owner, sinceOnGained, "stored while the filters change")
					passed := publishStored(t, owner, agent, "taken while the filters change")
					pull, err := consumers.Pull(context.Background(), session, fixedName(t, session))
					if err != nil {
						t.Errorf("pull %s: %v", session, err)
						return
					}
					defer pull.Stop()
					for {
						msg := next(t, pull)
						if err := msg.Ack(); err != nil {
							t.Errorf("ack: %v", err)
							return
						}
						if msg.StreamSeq == passed {
							return
						}
					}
				})
				return nil
			})
			err := row.write(ctx, consumers, session, []string{agent, sinceGained})
			consumers.SetDeleteSendFault(nil)
			if unseen == 0 {
				t.Fatalf("UNKNOWN: the write sent no delete of a counting consumer, so the row held no window open")
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("%s whose second read of the stream failed = %v, want that read's error", row.name, err)
			}

			waitForStoredState(t, owner, session)
			if err := row.write(context.Background(), consumers, session, []string{agent, sinceGained}); err != nil {
				t.Fatalf("the retried %s: %v", row.name, err)
			}
			if len(*calls) != 2 || (*calls)[1].restarted == nil || (*calls)[1].restarted.StartSeq != unseen {
				t.Fatalf("the rule was asked %d times and told %+v, want twice, the retry told of a restart at %d", len(*calls), *calls, unseen)
			}
			later := publishStored(t, owner, agent, "stored after the retry")
			pull := pullSession(t, consumers, session)
			if msg := next(t, pull); msg.StreamSeq != unseen {
				t.Fatalf("after the retry the consumer delivered %d first (the message after it is %d), want %d, the message stored on %s while its filters changed", msg.StreamSeq, later, unseen, sinceGained)
			}
			pull.Stop()

			waitForStoredState(t, owner, session)
			if err := row.write(context.Background(), consumers, session, []string{agent, sinceGained}); err != nil {
				t.Fatalf("the %s after the retry: %v", row.name, err)
			}
			if len(*calls) != 2 {
				t.Fatalf("the %s after the retry asked the rule again: %d questions in all, want the two before it", row.name, len(*calls))
			}
		})
	}
}

// The rows below hold the rewind rule in the fresh mode (consumernames.ModeFresh, the mode
// ENVOY_CONSUMER_NAMES=fresh selects): a write of a session's current whose filter gains
// sinceGained, which the rule answers a time for as cmd/listener's rule answers the key time of a
// project whose private form a filter gains, hands the session the messages on it that the
// current passed over before the write. The fresh mode restarts for the rule by a fresh name in
// the current's place (Names.Replace), never by a create again under the current's own name.

// freshPassOver is passOver in the fresh mode: session's current, which Ensure creates on its agent
// subject alone, passes over two messages stored on sinceGained, and the pull hands over and acks
// the agent message stored after them, so the current moves past both. It returns the sequences
// of the two passed over and of the delivered one, and the current's name.
func freshPassOver(t *testing.T, owner *Client, consumers *SessionConsumers, session string) (first, second, delivered uint64, current string) {
	t.Helper()
	agent := contracts.LegacyAgentSubject(session)
	created, err := consumers.Ensure(context.Background(), session, []string{agent}, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	first = publishStored(t, owner, sinceOnGained, "first passed over")
	second = publishStored(t, owner, sinceOnGained, "second passed over")
	delivered = publishStored(t, owner, agent, "delivered")
	pull := pullSessionNamed(t, consumers, session, created.Name)
	if msg := next(t, pull); msg.StreamSeq != delivered {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, delivered)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, delivered)
	info, err := consumers.Info(context.Background(), session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Delivered.Stream < second {
		t.Fatalf("UNKNOWN: the current's delivered stream sequence is %d, below %d: it has not passed the messages on %s over, so the row tests nothing", info.Delivered.Stream, second, sinceGained)
	}
	return first, second, delivered, created.Name
}

// requireFreshReplacement fails unless session's record names a current other than replaced,
// created at start, with no operation open, and returns that current's name.
func requireFreshReplacement(t *testing.T, store *consumernames.KVStore, session, replaced string, start uint64) string {
	t.Helper()
	record := selectionRecord(t, store, session)
	if record.Current == "" || record.Current == replaced || record.Op != nil || record.Start != start {
		t.Fatalf("record %+v, want a fresh name in place of %s, created at %d, with no operation open", record, replaced, start)
	}
	return record.Current
}

// A fresh-mode filter update that gains a subject the rule answers a time for replaces the
// current with a fresh name at the first sequence the stream stored at or after that time, with
// the new filter: the replacement delivers the messages on the gained subject the current passed
// over before the update, in stream order, and then the message after them the current had
// delivered and the session acked, once more. The rule is asked once, with the filters the current
// carried and the ones the update sets, and is told the replacement's start. An update in place
// keeps the current, past both messages.
func TestAFreshFilterUpdateReplacesTheCurrentAtTheFirstMessageStoredSinceTheRewindTime(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_fresh_since_update"
	agent := contracts.LegacyAgentSubject(session)
	first, second, delivered, current := freshPassOver(t, owner, consumers, session)
	before, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, first))
	if err := consumers.UpdateFilter(ctx, session, []string{agent, sinceGained}); err != nil {
		t.Fatalf("update filter: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("the rule was asked %d times, want once", len(*calls))
	}
	call := (*calls)[0]
	if call.session != session || !slices.Equal(call.current, before.Config.FilterSubjects) || !slices.Equal(call.next, targetOf(t, session, agent, sinceGained)) {
		t.Fatalf("the rule was asked %+v, want %s with the filters the current carried, %v, and the ones the update sets", call, session, before.Config.FilterSubjects)
	}
	replacement := requireFreshReplacement(t, store, session, current, first)
	want := SessionConsumerStart{Name: replacement, Created: true, StartSeq: first, StreamID: streamIDOf(t, consumers), AckFloor: first - 1}
	if call.restarted == nil || *call.restarted != want {
		t.Fatalf("the rule was told the restart %+v, want %+v", call.restarted, want)
	}
	pull := pullSessionNamed(t, consumers, session, replacement)
	for _, want := range []uint64{first, second, delivered} {
		if msg := next(t, pull); msg.StreamSeq != want {
			t.Fatalf("after the replace got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, pull, 300*time.Millisecond)
}

// A fresh-mode Ensure of a current whose filter gains a subject the rule answers a time for never
// starts the replacement above the sequence after the current's ack floor: a message the current
// delivered before that time and the session never acknowledged is delivered again first, then
// the message it passed over, then the one after it, which the session acked. Ensure answers the
// replacement's start, with Updated beside Created, since it found the current and changed it.
// An update in place keeps the current, past the message it passed over.
func TestAFreshEnsureReplacesTheCurrentAtTheRewindTimeNoHigherThanTheAckFloor(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_fresh_since_floor"
	agent := contracts.LegacyAgentSubject(session)
	created, err := consumers.Ensure(ctx, session, []string{agent}, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, agent, "held")
	passed := publishStored(t, owner, sinceOnGained, "passed over")
	later := publishStored(t, owner, agent, "later")
	pull := pullSessionNamed(t, consumers, session, created.Name)
	if msg := next(t, pull); msg.StreamSeq != held {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, held)
	}
	if msg := next(t, pull); msg.StreamSeq != later {
		t.Fatalf("second message = %d, want %d", msg.StreamSeq, later)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, passed))
	start, err := consumers.Ensure(ctx, session, []string{agent, sinceGained}, later+1)
	if err != nil {
		t.Fatalf("ensure with the gained subject: %v", err)
	}
	replacement := requireFreshReplacement(t, store, session, created.Name, held)
	if start != (SessionConsumerStart{Name: replacement, Created: true, Updated: true, StartSeq: held, StreamID: streamIDOf(t, consumers), AckFloor: held - 1}) {
		t.Fatalf("Ensure gaining a subject at the time of message %d with message %d unacked = %+v, want %s created at %d, the sequence after the current's floor", passed, held, start, replacement, held)
	}
	if len(*calls) != 1 {
		t.Fatalf("the rule was asked %d times, want once", len(*calls))
	}
	again := pullSessionNamed(t, consumers, session, replacement)
	for _, want := range []uint64{held, passed, later} {
		if msg := next(t, again); msg.StreamSeq != want {
			t.Fatalf("after the replace got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, again, 300*time.Millisecond)
}

// A fresh-mode restart at the floor whose filter gains a subject the rule answers a time for
// neither keeps a current with nothing awaiting an ack that passed messages over, as it keeps one
// otherwise, nor starts the current's replacement above the first message stored from that time
// on: the replacement, a fresh name, delivers the messages the current passed over, then the one
// after them it had delivered and the session acked, once more. A keep, whose update changes the
// filter in place, leaves the current past both.
func TestAFreshRestartAtFloorReplacesTheCurrentNoLaterThanTheRewindTime(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_fresh_since_relay"
	agent := contracts.LegacyAgentSubject(session)
	first, second, delivered, current := freshPassOver(t, owner, consumers, session)

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, first))
	start, err := consumers.RestartAtFloor(ctx, session, []string{agent, sinceGained})
	if err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	replacement := requireFreshReplacement(t, store, session, current, first)
	want := SessionConsumerStart{Name: replacement, Created: true, StartSeq: first, StreamID: streamIDOf(t, consumers), AckFloor: first - 1}
	if start != want {
		t.Fatalf("RestartAtFloor gaining a subject at the time of message %d with everything acked through %d = %+v, want %+v", first, delivered, start, want)
	}
	if len(*calls) != 1 || (*calls)[0].restarted == nil || *(*calls)[0].restarted != want {
		t.Fatalf("the rule was asked %d times and told %+v, want once and of the replace", len(*calls), *calls)
	}
	pull := pullSessionNamed(t, consumers, session, replacement)
	for _, want := range []uint64{first, second, delivered} {
		if msg := next(t, pull); msg.StreamSeq != want {
			t.Fatalf("after the replace got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, pull, 300*time.Millisecond)
}

// A fresh-mode restart whose replace's create fails leaves the replace open in the session's
// record, at the sequence after the current's floor, past the messages the current passed over on
// a subject its filter lacked. The next Ensure, whose filter gains that subject, settles the
// replace with its own create (Step 0): it asks the rule with the filters the current carried and
// the ones it sets, and creates the fresh name at the first message stored from the rule's time
// on, below the saved start. The fresh name delivers the two messages passed over, the one after
// them the session acked, and the one the current was handed and never acked, and the rule is
// told of that create. A create at the saved start delivers the last alone.
func TestAFreshCreateThatSettlesAnOpenReplaceAndGainsAFilterStartsNoLaterThanTheRewindTime(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := context.Background()
	const session = "ses_fresh_since_open_replace"
	agent := contracts.LegacyAgentSubject(session)
	first, second, delivered, current := freshPassOver(t, owner, consumers, session)
	unacked := publishStored(t, owner, agent, "handed over and never acked")
	pull := pullSessionNamed(t, consumers, session, current)
	if msg := next(t, pull); msg.StreamSeq != unacked {
		t.Fatalf("the message handed over = %d, want %d", msg.StreamSeq, unacked)
	}
	pull.Stop()
	before := waitForAckPending(t, consumers, session, 1)

	refused := errors.New("the test refuses the create")
	consumers.SetCreateFault(func(string) error { return refused })
	_, err := consumers.RestartAtFloor(ctx, session, []string{agent})
	consumers.SetCreateFault(nil)
	if !errors.Is(err, refused) {
		t.Fatalf("a restart whose create was refused = %v, want the refusal", err)
	}
	if record := selectionRecord(t, store, session); record.Op == nil || record.Op.Kind != consumernames.OpReplace || record.Op.Old != current || record.Start != unacked {
		t.Fatalf("UNKNOWN: the record after the refused restart is %+v, not a replace of %s open at %d, the sequence after the floor: the row tests nothing", record, current, unacked)
	}

	calls := rewindAt(consumers, storedAt(t, owner, sinceOnGained, first))
	settleCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start, err := consumers.Ensure(settleCtx, session, []string{agent, sinceGained}, 0)
	if err != nil {
		t.Fatalf("ensure after the refused create: %v", err)
	}
	replacement := requireFreshReplacement(t, store, session, current, first)
	if !start.Created || start.Name != replacement || start.StartSeq != first {
		t.Fatalf("Ensure settling the replace open at %d gaining %s = %+v, want %s created at %d, the first message stored from the rule's time on", unacked, sinceGained, start, replacement, first)
	}
	if len(*calls) != 1 {
		t.Fatalf("the rule was asked %d times, want once, by the create", len(*calls))
	}
	if call := (*calls)[0]; !slices.Equal(call.current, before.Config.FilterSubjects) || !slices.Equal(call.next, targetOf(t, session, agent, sinceGained)) || call.restarted == nil || *call.restarted != start {
		t.Fatalf("the rule was asked %+v, want the filters the current carried, %v, and the ones the create sets, and told of the create %+v", call, before.Config.FilterSubjects, start)
	}
	again := pullSessionNamed(t, consumers, session, replacement)
	for _, want := range []uint64{first, second, delivered, unacked} {
		if msg := next(t, again); msg.StreamSeq != want {
			t.Fatalf("after the create got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireNoMessage(t, again, 300*time.Millisecond)
}
