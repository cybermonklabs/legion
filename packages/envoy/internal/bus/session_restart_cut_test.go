//go:build testhooks

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const restartTimeLimit = 5 * time.Second

func TestARestartStoppedBeforeItsCreateSkipsNoMessage(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name            string
		past, elsewhere bool
	}{
		{name: "the next registration has no resume point"},
		{name: "the next registration's resume point is past the unseen message", past: true},
		{name: "a registration at another listener comes between the delete and the create", past: true, elsewhere: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, stopping := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			session, topic := fmt.Sprintf("ses_stopped_before_create_%d", i), "notifications.github.o.r.push"
			filters := []string{contracts.LegacyAgentSubject(session), topic}
			if _, err := stopping.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			unseen := publishStored(t, owner, topic, "unseen")
			pull := pullSession(t, stopping, session)
			requireNext(t, pull, unseen, "the message the session never sees")
			asked := uint64(0)
			if row.past {
				finished := publishStored(t, owner, topic, "finished")
				if err := requireNext(t, pull, finished, "a later message the session finishes").Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
				asked = finished + 1
			}
			pull.Stop()
			waitForAckPending(t, stopping, session, 1)

			following, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
			if err != nil {
				t.Fatalf("connect the next listener: %v", err)
			}
			t.Cleanup(following.Close)
			following.ackWait = pastTheDeadline(t)
			var registered error
			register := func() { _, registered = following.Ensure(ctx, session, filters, asked) }

			relay, stop := context.WithCancel(ctx)
			defer stop()
			stopping.SetDeleteAnswerFault(func(string) error {
				if row.elsewhere {
					register()
				} else {
					stop()
				}
				return nil
			})
			start, err := stopping.RestartAtFloor(relay, session, append(filters, "notifications.github.o.r.issue"))
			if !row.elsewhere {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("control: the restart stopped at its delete's answer = %+v, %v; want its relay's cancellation", start, err)
				}
				if _, err := stopping.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
					t.Fatalf("control: the consumer after the stopped restart: %v; want none, so that the next registration creates it", err)
				}
				stopping.Close()
				register()
			}
			if registered != nil {
				t.Fatalf("the registration at the next listener: %v", registered)
			}
			publishStored(t, owner, topic, "later")
			requireNext(t, pullSession(t, following, session), unseen, "the next listener delivers the message the session never saw")
		})
	}
}

func holdOneUnderAWaitingPull(t *testing.T, owner *Client, consumers *SessionConsumers, session, subject string) uint64 {
	t.Helper()
	held := publishStored(t, owner, subject, "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message the restart finds awaiting an ack")
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	return held
}

func requireMadeAgain(t *testing.T, consumers *SessionConsumers, session string, filters []string) SessionConsumerStart {
	t.Helper()
	start, err := consumers.RestartAtFloor(testwait.Context(t), session, append(filters, "notifications.github.o.r.push"))
	if err != nil || !start.Created {
		t.Fatalf("control: RestartAtFloor = %+v, %v; want the consumer made again", start, err)
	}
	return start
}

func TestALaterCreateAfterARestartHandsNoFinishedMessageAgain(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_restart_then_removed"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
	requireMadeAgain(t, consumers, session, filters)
	pull := pullSession(t, consumers, session)
	if err := requireNext(t, pull, held, "the message held across the restart").Ack(); err != nil {
		t.Fatalf("ack the held message: %v", err)
	}
	finished := publishStored(t, owner, filters[0], "finished")
	if err := requireNext(t, pull, finished, "a message the session finishes after the restart").Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckPending(t, consumers, session, 0)
	name, ok := SessionConsumerName(session)
	if !ok {
		t.Fatalf("no consumer name for %s", session)
	}
	if _, err := consumers.delete(ctx, name); err != nil {
		t.Fatalf("remove the consumer with no resume record written: %v", err)
	}
	later := publishStored(t, owner, filters[0], "later")
	if _, err := consumers.Ensure(ctx, session, filters, finished+1); err != nil {
		t.Fatalf("the later create: %v", err)
	}
	requireNext(t, pullSession(t, consumers, session), later, "the later create hands no finished message again")
}

func TestARestartLeavesAnotherWritersResumeRecord(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name             string
		duringTheRestart bool
	}{
		{"written before the restart", false},
		{"written after the restart's own", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			session := fmt.Sprintf("ses_restart_keeps_record_%d", i)
			filters := []string{contracts.LegacyAgentSubject(session)}
			if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			publishStored(t, owner, contracts.LegacyAgentSubject("ses_restart_bystander"), "so that the floor is above 0")
			holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
			var written error
			write := func() { _, written = consumers.recordResumeFloorAt(ctx, session, 0, time.Time{}) }
			if row.duringTheRestart {
				consumers.SetDeleteAnswerFault(func(string) error { write(); return nil })
			} else {
				write()
			}
			requireMadeAgain(t, consumers, session, filters)
			if written != nil {
				t.Fatalf("write the other record: %v", written)
			}
			state, err := consumers.streamState(ctx)
			if err != nil {
				t.Fatalf("stream state: %v", err)
			}
			if floor, ok, err := consumers.resumeFloor(ctx, session, state.id); err != nil || !ok || floor != 0 {
				t.Fatalf("the resume record after the restart = floor %d, held %t, %v; want the other writer's floor 0", floor, ok, err)
			}
		})
	}
}

func restartWhoseCreateFails(t *testing.T, consumers *SessionConsumers, session string, filters []string) {
	t.Helper()
	consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
	defer consumers.SetCreateFault(nil)
	if start, err := consumers.RestartAtFloor(testwait.Context(t), session, append(filters, "notifications.github.o.r.push")); err == nil {
		t.Fatalf("control: RestartAtFloor whose create faulted = %+v, want an error", start)
	}
}

func heldRestartSession(t *testing.T, session string) (*Client, *SessionConsumers, []string, uint64) {
	t.Helper()
	owner, consumers := sessionConsumersOnStream(t)
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(testwait.Context(t), session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	publishStored(t, owner, contracts.LegacyAgentSubject(session+"_bystander"), "so that the floor is above 0")
	return owner, consumers, filters, holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
}

func requireResumeFloor(t *testing.T, consumers *SessionConsumers, session string, want uint64, held bool) {
	t.Helper()
	ctx := testwait.Context(t)
	state, err := consumers.streamState(ctx)
	if err != nil {
		t.Fatalf("stream state: %v", err)
	}
	if floor, ok, err := consumers.resumeFloor(ctx, session, state.id); err != nil || ok != held || floor != want {
		t.Fatalf("the session's resume record = floor %d, held %t, %v; want floor %d, held %t", floor, ok, err, want, held)
	}
}

func TestARestartKeepsADeregistrationRecordedUnderItsRead(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_beside_a_deregistration"
	owner, consumers, filters, held := heldRestartSession(t, session)
	ctx := testwait.Context(t)
	other := anotherListener(t)
	var once sync.Once
	var written error
	consumers.recordFault = func(string) error {
		once.Do(func() { _, written = other.recordResumeFloorAt(ctx, session, held-1, time.Time{}) })
		return nil
	}
	start := requireMadeAgain(t, consumers, session, filters)
	if written != nil {
		t.Fatalf("write the deregistration's record: %v", written)
	}
	kinds := map[SessionConsumerStepKind]int{}
	for _, step := range start.Steps {
		kinds[step.Kind]++
	}
	if want := map[SessionConsumerStepKind]int{ConsumerFound: 2, ConsumerReplaced: 1, ConsumerCreateSent: 1}; !maps.Equal(kinds, want) {
		t.Errorf("the restart whose record came second took %v steps of each kind, want %v: its consumer read twice, and replaced once", kinds, want)
	}
	if _, err := other.delete(ctx, fixedName(t, session)); err != nil {
		t.Fatalf("the deregistration's delete: %v", err)
	}
	later := publishStored(t, owner, filters[0], "later")
	if _, err := other.Ensure(ctx, session, filters, later); err != nil {
		t.Fatalf("the session's next registration: %v", err)
	}
	requireConsumerStart(t, other, session, held, "the first message the deregistration left the session")
}

func TestARestartPutsARecordBackWithoutLengtheningItsLife(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_over_an_older_record"
	owner, consumers, filters, _ := heldRestartSession(t, session)
	ctx := testwait.Context(t)
	if _, err := consumers.recordResumeFloorAt(ctx, session, 0, time.Time{}); err != nil {
		t.Fatalf("record the older floor: %v", err)
	}
	subject := SessionResumeSubject(session)
	first, err := owner.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatalf("read the older record: %v", err)
	}
	requireMadeAgain(t, consumers, session, filters)
	back, err := owner.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatalf("read the record put back: %v", err)
	}
	var record struct {
		Since time.Time `json:"since"`
	}
	if err := json.Unmarshal(back.Data, &record); err != nil {
		t.Fatalf("decode the record put back: %v", err)
	}
	if back.Sequence == first.Sequence || !record.Since.Equal(first.Time) {
		t.Fatalf("the record put back, stored at %d over the one at %d, counts its life from %s; want %s, when the older one was written", back.Sequence, first.Sequence, record.Since, first.Time)
	}

	state, err := consumers.streamState(ctx)
	if err != nil {
		t.Fatalf("stream state: %v", err)
	}
	expired, err := json.Marshal(map[string]any{"floor": 0, "stream_id": state.id, "since": time.Now().Add(-streamDuplicateWindow - time.Minute)})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if _, err := owner.publishStoredRaw(ctx, subject, expired, nil); err != nil {
		t.Fatalf("store a record past its life: %v", err)
	}
	requireResumeFloor(t, consumers, session, 0, false)
}

func TestARestartDoesNotPutBackARecordAnEarlierRestartLeft(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_after_one_left_behind"
	_, consumers, filters, held := heldRestartSession(t, session)
	ctx := testwait.Context(t)
	restartWhoseCreateFails(t, consumers, session, filters)
	next := anotherListener(t)
	if _, err := next.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("the registration at the next listener: %v", err)
	}
	pull := pullSession(t, next, session)
	requireNext(t, pull, held, "the message held before the failed restart")
	pull.Stop()
	waitForAckPending(t, next, session, 1)
	requireMadeAgain(t, next, session, filters)
	requireResumeFloor(t, next, session, 0, false)
}

func TestACreateAfterAFailedRestartLeavesAnotherWritersResumeRecord(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_record_sequence_taken_again"
	_, consumers, filters, _ := heldRestartSession(t, session)
	ctx := testwait.Context(t)
	restartWhoseCreateFails(t, consumers, session, filters)
	if _, err := consumers.recordResumeFloorAt(ctx, session, 0, time.Time{}); err != nil {
		t.Fatalf("record another listener's deregistration: %v", err)
	}
	consumers.pendingMu.Lock()
	_, ok := consumers.restartRecords[fixedName(t, session)]
	consumers.pendingMu.Unlock()
	if !ok {
		t.Fatal("control: the failed restart kept nothing of its record")
	}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireResumeFloor(t, consumers, session, 0, true)
}

func TestADeregistrationAfterAFailedRestartForgetsTheRestartsRecord(t *testing.T) {
	t.Parallel()
	const session = "ses_deregistered_after_a_failed_restart"
	_, consumers, filters, _ := heldRestartSession(t, session)
	restartWhoseCreateFails(t, consumers, session, filters)
	if _, err := consumers.Delete(testwait.Context(t), session, nil); err != nil {
		t.Fatalf("delete: %v", err)
	}
	consumers.pendingMu.Lock()
	defer consumers.pendingMu.Unlock()
	if len(consumers.restartRecords) != 0 {
		t.Fatalf("the listener still holds %v of the deregistered session's restart", consumers.restartRecords)
	}
}

func lastResumeRecord(t *testing.T, owner *Client, session string) SessionResumeRecord {
	t.Helper()
	stored, err := owner.LastStoredMessage(testwait.Context(t), SessionResumeSubject(session))
	if err != nil {
		t.Fatalf("read the resume record of %s: %v", session, err)
	}
	var record SessionResumeRecord
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		t.Fatalf("decode the resume record of %s: %v", session, err)
	}
	return record
}

func foundGone(start SessionConsumerStart) bool {
	return slices.ContainsFunc(start.Steps, func(step SessionConsumerStep) bool { return step.Kind == ConsumerMissing })
}

func finishedRestartSession(t *testing.T, session string) (*Client, *SessionConsumers, []string, uint64) {
	t.Helper()
	owner, consumers := sessionConsumersOnStream(t)
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(testwait.Context(t), session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	finished := publishStored(t, owner, filters[0], "finished")
	pull := pullSession(t, consumers, session)
	if err := requireNext(t, pull, finished, "a message the session finishes, so that the floor is above 0").Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	return owner, consumers, filters, holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
}

func TestADeregistrationThatFindsTheConsumerGoneWritesItsOwnRecordOverACutRestartsMark(t *testing.T) {
	t.Parallel()
	const session = "ses_deregistered_after_a_cut_restart"
	owner, cut, filters, _ := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	ctx := testwait.Context(t)
	mark := lastResumeRecord(t, owner, session)
	if mark.Restart == "" || mark.Floor == 0 {
		t.Fatalf("control: the cut restart left the record %+v; want a restart's mark above floor 0", mark)
	}
	deleted, err := anotherListener(t).Delete(ctx, session, nil)
	if err != nil {
		t.Fatalf("the deregistration at another listener: %v", err)
	}
	next := anotherListener(t)
	start, restarted := next.RestartAtFloor(ctx, session, filters)
	if !errors.Is(restarted, ErrSessionConsumerNotFound) {
		t.Fatalf("the restart at a third listener after the deregistration = %+v, %v; want %v, which makes no consumer for the gone session", start, restarted, ErrSessionConsumerNotFound)
	}
	if _, err := next.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of the gone session %s reads %v after that restart, want none", session, err)
	}
	if record := lastResumeRecord(t, owner, session); record.Restart != "" || record.Floor != mark.Floor || record.StreamID != mark.StreamID || deleted.Floor != mark.Floor || deleted.Deleted {
		t.Fatalf("the deregistration = %+v over the mark %+v, leaving the record %+v; want nothing deleted and its own record at the mark's floor, answered", deleted, mark, record)
	}
}

func TestAStartOnePastTheStreamsEndStaysPastItAfterTheRestartsOwnRecord(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name                      string
		createFails, deregistered bool
	}{
		{name: "made again for a waiting request"},
		{name: "the create fails, then the session registers", createFails: true},
		{name: "the create fails, a deregistration comes, then the session registers", createFails: true, deregistered: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			session := fmt.Sprintf("ses_one_past_the_end_%d", i)
			filters := []string{contracts.LegacyAgentSubject(session)}
			held := publishStored(t, owner, filters[0], "held")
			createAsAnEarlierBuild(t, consumers, session, filters, 2)
			restart := consumers.RestartAtFloor
			if row.createFails {
				consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
			} else {
				pullSession(t, consumers, session)
				waitUntil(t, "a pull request to wait", func() (bool, string) {
					waiting := consumerInfo(t, consumers, session).NumWaiting
					return waiting > 0, fmt.Sprintf("NumWaiting %d", waiting)
				})
				restart = consumers.RestartAtFloorDroppingRequests
			}
			if _, err := restart(ctx, session, filters); (err != nil) != row.createFails {
				t.Fatalf("restart: %v", err)
			}
			consumers.SetCreateFault(nil)
			if row.deregistered {
				if _, err := consumers.Delete(ctx, session, nil); err != nil {
					t.Fatalf("delete: %v", err)
				}
			}
			if row.createFails {
				if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
					t.Fatalf("the next registration: %v", err)
				}
			}
			requireConsumerStart(t, consumers, session, held, "the stream's first message, which a start past the end must not skip")
		})
	}
}

func TestALostCreateAfterALossIsMadeAgainAsAStartAfterALoss(t *testing.T) {
	t.Parallel()
	type makesAgain = func(consumers *SessionConsumers) func(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error)
	byRestart := func(consumers *SessionConsumers) func(context.Context, string, []string) (SessionConsumerStart, error) {
		return consumers.RestartAtFloor
	}
	byRegistration := func(consumers *SessionConsumers) func(context.Context, string, []string) (SessionConsumerStart, error) {
		return func(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
			return consumers.Ensure(ctx, sessionID, subjects, 0)
		}
	}
	for _, row := range []struct {
		name, session string
		again         makesAgain
		told          bool
	}{
		{"by the relay's next restart", "ses_loss_create_lost_restart", byRestart, false},
		{"by a registration", "ses_loss_create_lost_registration", byRegistration, false},
		{"by the relay's next restart, once an answer told the session", "ses_loss_create_lost_told_restart", byRestart, true},
		{"by a registration, once an answer told the session", "ses_loss_create_lost_told_registration", byRegistration, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			filters := []string{contracts.LegacyAgentSubject(row.session)}
			owner, observer := sessionConsumersOnStream(t)
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, row.session)))
			fake := clocktest.New(time.Now())
			consumers := sessionConsumersOn(relayedClient(t, relay, WithClock(fake), withLossAtOnce()), 0, nil)
			consumers.ackWait, consumers.pastEndWait = observer.ackWait, -1
			first := publishStored(t, owner, filters[0], "held")
			createAsAnEarlierBuild(t, observer, row.session, filters, 2)
			replaced := consumerInfo(t, observer, row.session).Created

			relay.Arm(1)
			began := fake.Now()
			ctx, cancel := clock.WithShownTimeout(fake, testwait.Context(t), restartTimeLimit)
			defer cancel()
			lost := runCall(func() (SessionConsumerStart, error) { return consumers.RestartAtFloor(ctx, row.session, filters) })
			awaitSent(t, relay, 1, "the restart's create, which no server answers")
			moveTo(t, fake, began.Add(restartTimeLimit), "the restart's bound")
			if start, err := lost.await(t, "the restart to end at its bound"); !errors.Is(err, context.DeadlineExceeded) || !consumers.CreateUnderWay(row.session) {
				t.Fatalf("control: the restart, whose create no server answers, = %+v, %v, under way %t; want its deadline and the create under way", start, err, consumers.CreateUnderWay(row.session))
			}
			if start, _ := consumers.StartUnderWay(row.session); !start.PriorCreated.Equal(replaced) {
				t.Errorf("the restart's create names the consumer of %s as the one that it replaces, want the one made at %s", start.PriorCreated, replaced)
			}

			if row.told {
				consumers.LossTold(row.session)
			}
			fake.Set(fake.Now().Add(unansweredCreateSettles))
			start, err := row.again(consumers)(testwait.Context(t), row.session, filters)
			if err != nil || !start.Created || start.StartSeq != first {
				t.Fatalf("the start after the lost create = %+v, %v; want the consumer made at the stream's first message %d", start, err, first)
			}
			switch {
			case row.told && start.Clamped:
				t.Errorf("the start after the lost create = %+v; want no loss told, since an answer told the session of the one before", start)
			case !row.told && !start.Clamped:
				t.Errorf("the start after the lost create = %+v; want it told as a start after a loss, since nobody has told the session of the one before", start)
			}
		})
	}
}

func TestARestartThatCannotRecordItsFloorDeletesNothing(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_restart_unrecorded"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	before := waitForAckPending(t, consumers, session, 1)

	unwritten := errors.New("the resume record was not written")
	consumers.recordFault = func(string) error { return unwritten }
	if start, err := consumers.RestartAtFloor(ctx, session, append(filters, "notifications.github.o.r.push")); !errors.Is(err, unwritten) {
		t.Fatalf("RestartAtFloor whose record cannot be written = %+v, %v; want that failure", start, err)
	}
	if after := consumerInfo(t, consumers, session); !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer created at %s was made again at %s, want it left as it was", before.Created, after.Created)
	}
}

func restartOnACluster(t *testing.T, consumers *SessionConsumers, sessionID string, filters []string) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		try, cancel := context.WithTimeout(ctx, restartTimeLimit)
		start, err := consumers.RestartAtFloor(try, sessionID, filters)
		end, _ := try.Deadline()
		unanswered := !time.Now().Before(end)
		cancel()
		if err == nil {
			return start
		}
		if !unanswered || ctx.Err() != nil {
			t.Fatalf("restart at floor: %v", err)
		}
		t.Logf("the cluster left a call of the restart unanswered for %s, so it is made again: %v", restartTimeLimit, err)
	}
}

// pullOnACluster starts the pull once the consumer's leader answers a pull request that comes through the listener's
// own server. The consumer's copies can all be settled before that server knows of the leader's subscription, and
// until then a pull request finds no responder. The leader refuses the malformed one here, so it takes no message.
func pullOnACluster(t *testing.T, consumers *SessionConsumers, sessionID string) *SessionPull {
	t.Helper()
	name := fixedName(t, sessionID)
	testnats.AwaitConsumerCopies(t, consumers.client.JS(), Stream, name, 3)
	testwait.Eventually(t, "the consumer's leader to answer a pull request", func() bool {
		answer, err := consumers.client.Conn.Request(consumerAPI("MSG.NEXT", name), []byte(`{"batch":"none"}`), time.Second)
		return err == nil && answer.Header.Get("Status") == "400"
	})
	return pullSession(t, consumers, sessionID)
}

func TestRepliesAroundARestartThatMakesTheConsumerAgainLoseNoMessageAfterAChangeOfLeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	for _, tc := range []struct{ name, session, reply string }{
		{"progresses", "ses_stray_progress", "+WPI"},
		{"naks with a delay", "ses_stray_nak", `-NAK {"delay": 3600000000000}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := clusterSessionConsumers(t, cluster)
			ctx := testwait.Context(t)
			agent := contracts.LegacyAgentSubject(tc.session)
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, tc.session, []string{agent}, 0)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			lower, higher := publishStored(t, owner, agent, "lower"), publishStored(t, owner, agent, "higher")
			pull := pullOnACluster(t, consumers, tc.session)
			requireNext(t, pull, lower, "the message the session never sees")
			held := requireNext(t, pull, higher, "the message another listener still answers for")
			pull.Stop()
			before := waitForAckPending(t, consumers, tc.session, 2)

			reply := func() error {
				return errors.Join(
					owner.Conn.Publish(held.SessionAcker.(sessionAck).msg.Reply, []byte(tc.reply)),
					owner.Conn.FlushWithContext(ctx))
			}
			if err := reply(); err != nil {
				t.Fatalf("reply before the restart: %v", err)
			}
			restarting, end := context.WithCancel(ctx)
			defer end()
			replied := make(chan error, 1)
			go func() {
				var err error
				for err == nil && restarting.Err() == nil {
					err = reply()
				}
				replied <- errors.Join(err, reply())
			}()
			restartOnACluster(t, consumers, tc.session, []string{agent, "notifications.github.o.r.push"})
			end()
			if err := testwait.Receive(t, "the last reply after the restart", replied); err != nil {
				t.Fatalf("the replies during and after the restart: %v", err)
			}
			if after := consumerInfo(t, consumers, tc.session); after.Created.Equal(before.Created) {
				t.Fatalf("control: the restart kept the consumer created at %s, want it made again for the changed filter", before.Created)
			}
			moveConsumerLeader(t, owner.Conn, owner.JS(), fixedName(t, tc.session))

			later := publishStored(t, owner, agent, "later")
			again := pullOnACluster(t, consumers, tc.session)
			for _, seq := range []uint64{lower, higher, later} {
				requireNext(t, again, seq, "the session gets each message that it has not finished")
			}
		})
	}
}

func TestARestartAfterAChangeOfLeaderStartsAtItsConsumersOwnStart(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	for _, tc := range []struct {
		name, session, topic string
		follows              []string
		madeAgain            bool
	}{
		{name: "it keeps the consumer", session: "ses_leader_kept", topic: "notifications.github.o.kept.push"},
		{name: "it makes the consumer again for a changed filter", session: "ses_leader_again", topic: "notifications.github.o.again.push", follows: []string{"notifications.github.o.again.issue"}, madeAgain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := clusterSessionConsumers(t, cluster)
			ctx := testwait.Context(t)
			filters := []string{contracts.LegacyAgentSubject(tc.session), tc.topic}
			var before uint64
			for i := range 3 {
				before = publishStored(t, owner, tc.topic, fmt.Sprintf("before the session's start %d", i))
			}
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, tc.session, filters, before+1)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			unseen := publishStored(t, owner, tc.topic, "unseen")
			pull := pullOnACluster(t, consumers, tc.session)
			requireNext(t, pull, unseen, "the message the session never sees")
			pull.Stop()
			waitForAckPending(t, consumers, tc.session, 1)

			moveConsumerLeader(t, owner.Conn, owner.JS(), fixedName(t, tc.session))
			led := waitForAckPending(t, consumers, tc.session, 1)
			if led.AckFloor.Stream != 0 {
				t.Fatalf("control: the new leader reports the ack floor %d, want 0, as a leader does that does not hold the start of a consumer that never had an ack", led.AckFloor.Stream)
			}

			if start := restartOnACluster(t, consumers, tc.session, append(filters, tc.follows...)); start.StartSeq != before+1 {
				t.Fatalf("the restart = %+v; want the consumer's own start, %d", start, before+1)
			}
			if after := consumerInfo(t, consumers, tc.session); after.Created.Equal(led.Created) == tc.madeAgain {
				t.Fatalf("control: the consumer created at %s is now the one created at %s, want made again %t", led.Created, after.Created, tc.madeAgain)
			}
			requireNext(t, pullOnACluster(t, consumers, tc.session), unseen, "the session's first message; a start from the server's own floor delivers the ones stored before the session's start")
		})
	}
}

func confirmedThenHeld(t *testing.T, owner *Client, consumers *SessionConsumers, session, subject string) uint64 {
	t.Helper()
	publishStored(t, owner, contracts.LegacyAgentSubject(session+"_bystander"), "so that the floor is above 0")
	confirmed, held := publishStored(t, owner, subject, "confirmed"), publishStored(t, owner, subject, "held")
	pull := pullSession(t, consumers, session)
	if err := requireNext(t, pull, confirmed, "the message the session confirms").Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	requireNext(t, pull, held, "the message the restart finds awaiting an ack")
	pull.Stop()
	waitForAckFloor(t, consumers, session, confirmed)
	waitForAckPending(t, consumers, session, 1)
	waitForStoredState(t, owner, session)
	return confirmed
}

func TestARestartKeepsTheConsumerOfASessionThatReturnedAfterItsRead(t *testing.T) {
	t.Parallel()
	owner, other := sessionConsumersOnStream(t)
	proxy := testnats.StartProxy(t, testnats.URL(t))
	restarting, err := ConnectSessionConsumers([]string{proxy.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect the listener that restarts: %v", err)
	}
	t.Cleanup(restarting.Close)
	restarting.ackWait = pastTheDeadline(t)
	ctx := testwait.Context(t)
	const session = "ses_returned_after_a_restarts_read"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := other.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	confirmed := confirmedThenHeld(t, owner, other, session, filters[0])
	delivered := consumerInfo(t, other, session).Delivered.Stream

	record := proxy.WithholdPublishAck(Stream, lastSeqOf(t, other)+1)
	restart := runCall(func() (SessionConsumerStart, error) {
		return restarting.RestartAtFloor(ctx, session, append(filters, "notifications.github.o.r.push"))
	})
	testwait.Receive(t, "the restart to wait for the answer to its resume record", record.Held())
	if _, err := other.Delete(ctx, session, nil); err != nil {
		t.Fatalf("stop the session at the other listener: %v", err)
	}
	returned, err := other.Ensure(ctx, session, filters, confirmed)
	if err != nil || !returned.Created || returned.StartSeq != confirmed {
		t.Fatalf("control: the session's return at the other listener = %+v, %v; want a new consumer that starts at %d", returned, err, confirmed)
	}
	waitForStoredState(t, owner, session)
	record.Release()
	start, err := restart.await(t, "the restart to end")
	if err != nil {
		t.Fatalf("the restart: %v", err)
	}
	if start.LostDelivered != delivered {
		t.Errorf("the restart answers that the consumer before this one had delivered up to %d, want %d: the relay counts the messages that come again by it", start.LostDelivered, delivered)
	}

	requireConsumerStart(t, other, session, confirmed, "the session asked for its confirmed message again")
	if created := consumerInfo(t, other, session).Created; !created.Equal(returned.CreatedAt) {
		t.Errorf("the consumer of %s was created at %s, want %s: the restart replaced a consumer that it did not read", session, created, returned.CreatedAt)
	}
}

func TestAStartThatAFailedRestartLeftStartsNoSessionLaterThanItAsks(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_returned_after_a_failed_restart"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	confirmed := confirmedThenHeld(t, owner, consumers, session, filters[0])
	restartWhoseCreateFails(t, consumers, session, filters)
	if _, err := anotherListener(t).Delete(ctx, session, nil); err != nil {
		t.Fatalf("stop the session at another listener: %v", err)
	}
	if left, ok := consumers.pendingStart(fixedName(t, session)); !ok || left <= confirmed {
		t.Fatalf("control: the failed restart left the start %d, %t; want one after %d", left, ok, confirmed)
	}
	if _, err := consumers.Ensure(ctx, session, filters, confirmed); err != nil {
		t.Fatalf("the session's return: %v", err)
	}
	requireConsumerStart(t, consumers, session, confirmed, "the session asked for its confirmed message again")
}

type lostRestart struct {
	consumers, observer *SessionConsumers
	relay               *testnats.UnansweredRelay
	fake                *clocktest.Fake
	replaced            time.Time
	confirmed           uint64
	owed                uint64
	asked               []ConsumerRead
}

func newLostRestart(t *testing.T, session string, filters []string) *lostRestart {
	t.Helper()
	owner, observer := sessionConsumersOnStream(t)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	r := &lostRestart{observer: observer, relay: relay, fake: fake,
		consumers: sessionConsumersOn(relayedClient(t, relay, WithClock(fake), withLossAtOnce()), 0, nil)}
	r.consumers.ackWait = observer.ackWait
	r.consumers.SetPromised(func(_ context.Context, _ string, read ConsumerRead) (uint64, error) {
		r.asked = append(r.asked, read)
		return r.owed, nil
	})
	made, err := observer.Ensure(testwait.Context(t), session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	r.replaced, r.confirmed = made.CreatedAt, confirmedThenHeld(t, owner, observer, session, filters[0])

	r.loseCreateOf(t, session, "the restart", func(ctx context.Context) (SessionConsumerStart, error) {
		return r.consumers.RestartAtFloor(ctx, session, append(filters, "notifications.github.o.r.push"))
	})
	return r
}

func (r *lostRestart) loseCreateOf(t *testing.T, session, what string, call func(ctx context.Context) (SessionConsumerStart, error)) {
	t.Helper()
	r.relay.Arm(1)
	sent := r.fake.Now()
	ctx, cancel := clock.WithShownTimeout(r.fake, testwait.Context(t), restartTimeLimit)
	defer cancel()
	lost := runCall(func() (SessionConsumerStart, error) { return call(ctx) })
	awaitSent(t, r.relay, 1, "the create of "+what+", which no server answers")
	moveTo(t, r.fake, sent.Add(restartTimeLimit), "the bound of "+what)
	if start, err := lost.await(t, what+" to end at its bound"); !errors.Is(err, context.DeadlineExceeded) || !r.consumers.CreateUnderWay(session) {
		t.Fatalf("control: %s, whose create no server answers, = %+v, %v, under way %t; want its deadline and the create under way", what, start, err, r.consumers.CreateUnderWay(session))
	}
}

func (r *lostRestart) settles() { r.fake.Set(r.fake.Now().Add(unansweredCreateSettles)) }

func TestALostCreateOfARestartKeepsWhatTheRestartRead(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_create_lost"
	filters := []string{contracts.LegacyAgentSubject(session)}
	r := newLostRestart(t, session, filters)
	r.settles()
	start, err := r.consumers.RestartAtFloor(testwait.Context(t), session, filters)
	if err != nil || !start.Created || start.StartSeq != r.confirmed+1 {
		t.Fatalf("the restart after the lost create = %+v, %v; want the consumer made at %d, after the confirmed message", start, err, r.confirmed+1)
	}
	if len(r.asked) != 2 || !r.asked[1].Created.Equal(r.replaced) || r.asked[1] != r.asked[0] {
		t.Errorf("the restarts asked for registrations since %+v, want twice since the read of the consumer created at %s", r.asked, r.replaced)
	}
}

func TestALostCreateLeavesAnEarlierPendingStart(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_create_lost_owed_earlier"
	filters := []string{contracts.LegacyAgentSubject(session)}
	r, ctx := newLostRestart(t, session, filters), testwait.Context(t)
	r.owed = r.confirmed
	if start, err := r.consumers.RestartAtFloor(ctx, session, filters); !errors.Is(err, ErrSessionConsumerCreating) {
		t.Fatalf("control: the restart beside the unanswered create = %+v, %v; want ErrSessionConsumerCreating", start, err)
	}
	r.owed = 0
	r.settles()
	if start, err := r.consumers.RestartAtFloor(ctx, session, filters); err != nil || !start.Created {
		t.Fatalf("the restart after the lost create = %+v, %v; want the consumer made", start, err)
	}
	requireConsumerStart(t, r.observer, session, r.confirmed, "the session asked for its confirmed message again")
}

func TestALostCreateOfARegistrationKeepsWhatAnEarlierRestartRead(t *testing.T) {
	t.Parallel()
	const session = "ses_return_create_lost"
	filters := []string{contracts.LegacyAgentSubject(session)}
	r := newLostRestart(t, session, filters)
	r.settles()
	r.loseCreateOf(t, session, "the session's return", func(ctx context.Context) (SessionConsumerStart, error) {
		return r.consumers.Ensure(ctx, session, filters, r.confirmed)
	})
	r.settles()
	if start, err := r.consumers.RestartAtFloor(testwait.Context(t), session, filters); err != nil || !start.Created {
		t.Fatalf("the restart after the lost creates = %+v, %v; want the consumer made", start, err)
	}
	requireConsumerStart(t, r.observer, session, r.confirmed, "the session asked for its confirmed message again")
	if len(r.asked) != 2 || r.asked[1] != r.asked[0] {
		t.Errorf("the restarts asked for registrations since %+v, want twice since the read of the consumer created at %s", r.asked, r.replaced)
	}
}

func TestAnEarlierConsumerOfAnotherCallLeavesAnUnansweredCreateUnderWay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		early         bool
	}{
		{name: "it starts later than the session is owed", session: "ses_beside_an_earlier_one"},
		{name: "it starts early enough", session: "ses_beside_an_early_one", early: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			filters := []string{contracts.LegacyAgentSubject(row.session)}
			r, ctx := newLostRestart(t, row.session, filters), testwait.Context(t)
			standing, err := r.observer.Ensure(ctx, row.session, filters, r.confirmed)
			if err != nil || !standing.Created || standing.StartSeq != r.confirmed {
				t.Fatalf("control: the other call's consumer = %+v, %v; want one at %d, before the create under way", standing, err, r.confirmed)
			}
			waitForStoredState(t, r.observer.client, row.session)
			if !row.early {
				r.owed = r.confirmed - 1
			}

			start, err := r.consumers.RestartAtFloor(ctx, row.session, filters)
			switch {
			case row.early && (err != nil || start.Created):
				t.Errorf("the restart beside the unanswered create = %+v, %v; want the other call's consumer kept", start, err)
			case !row.early && !errors.Is(err, ErrSessionConsumerCreating):
				t.Errorf("the restart beside the unanswered create = %+v, %v; want ErrSessionConsumerCreating", start, err)
			}
			if sent := r.relay.Sent(); sent != 1 || !r.consumers.CreateUnderWay(row.session) {
				t.Errorf("%d creates of the consumer were sent, one under way: %t; want one, which the server can still make", sent, r.consumers.CreateUnderWay(row.session))
			}
			if info := consumerInfo(t, r.observer, row.session); !info.Created.Equal(standing.CreatedAt) {
				t.Errorf("the consumer of %s was created at %s, want the other call's of %s", row.session, info.Created, standing.CreatedAt)
			}

			r.settles()
			if _, err := r.consumers.RestartAtFloor(ctx, row.session, filters); err != nil {
				t.Fatalf("the restart once the create can no longer be made: %v", err)
			}
			want := r.confirmed
			if !row.early {
				want = r.owed
			}
			requireConsumerStart(t, r.observer, row.session, want, "the start that the session is owed")
		})
	}
}

func TestAStartThatAFailedRestartLeftOutlivesTheRecordOfThatRestart(t *testing.T) {
	t.Parallel()
	const session = "ses_left_start_and_its_record"
	owner, consumers := sessionConsumersOnStream(t)
	ctx, other := testwait.Context(t), anotherListener(t)
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	confirmed := confirmedThenHeld(t, owner, consumers, session, filters[0])
	consumers.SetPromised(func(context.Context, string, ConsumerRead) (uint64, error) { return confirmed, nil })
	deleted := false
	consumers.recordFault = func(string) (err error) {
		deleted, err = other.delete(ctx, fixedName(t, session))
		return err
	}
	restartWhoseCreateFails(t, consumers, session, filters)
	consumers.recordFault = nil
	if !deleted {
		t.Fatal("control: the consumer was not deleted between the two reads of the restart")
	}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("the session's next registration: %v", err)
	}
	requireConsumerStart(t, consumers, session, confirmed, "the start that the failed restart owed the session")
}

func TestAStartThatAFailedRestartLeftEndsWithALaterResumeRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		confirms      bool
	}{
		{name: "the session confirmed more at another listener", session: "ses_left_start_repeats", confirms: true},
		{name: "the session asked for an earlier message at another listener", session: "ses_left_start_skips"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx, other := testwait.Context(t), anotherListener(t)
			filters := []string{contracts.LegacyAgentSubject(row.session)}
			if _, err := consumers.Ensure(ctx, row.session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			confirmed := confirmedThenHeld(t, owner, consumers, row.session, filters[0])
			restartWhoseCreateFails(t, consumers, row.session, filters)

			asked, want := confirmed, confirmed
			if row.confirms {
				asked = 0
			}
			returned, err := other.Ensure(ctx, row.session, filters, asked)
			if err != nil || !returned.Created {
				t.Fatalf("the session's return at another listener = %+v, %v; want a new consumer", returned, err)
			}
			if row.confirms {
				pull := pullSession(t, other, row.session)
				if err := requireNext(t, pull, returned.StartSeq, "the message that the restart found awaiting an ack").Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
				waitForAckFloor(t, other, row.session, returned.StartSeq)
				pull.Stop()
				want = returned.StartSeq + 1
			}
			waitForStoredState(t, owner, row.session)
			if _, err := other.Delete(ctx, row.session, nil); err != nil {
				t.Fatalf("stop the session at another listener: %v", err)
			}

			if _, err := consumers.Ensure(ctx, row.session, filters, 0); err != nil {
				t.Fatalf("the session's return: %v", err)
			}
			requireConsumerStart(t, consumers, row.session, want, "the first message that the session did not confirm at the other listener")
		})
	}
}

func TestARestartOfAnotherListenerMakesTheGoneConsumerFromACutRestartsRecordAlone(t *testing.T) {
	t.Parallel()
	unreadable := errors.New("the resume record could not be read")
	for i, row := range []struct {
		name      string
		leave     func(t *testing.T, owner *Client, consumers *SessionConsumers, session string, filters []string)
		readFault func(sessionID string) error
		made      bool
	}{
		{name: "a restart cut before its create wrote the record", made: true, leave: func(t *testing.T, _ *Client, consumers *SessionConsumers, session string, filters []string) {
			restartWhoseCreateFails(t, consumers, session, filters)
		}},
		{name: "a deregistration wrote the record", leave: func(t *testing.T, _ *Client, consumers *SessionConsumers, session string, _ []string) {
			if _, err := consumers.Delete(testwait.Context(t), session, nil); err != nil {
				t.Fatalf("delete: %v", err)
			}
		}},
		{name: "nothing wrote a record", leave: func(t *testing.T, _ *Client, consumers *SessionConsumers, session string, _ []string) {
			if _, err := consumers.delete(testwait.Context(t), fixedName(t, session)); err != nil {
				t.Fatalf("delete with no record: %v", err)
			}
		}},
		{name: "a cut restart wrote the record for another stream", leave: func(t *testing.T, owner *Client, consumers *SessionConsumers, session string, _ []string) {
			ctx := testwait.Context(t)
			if _, err := consumers.delete(ctx, fixedName(t, session)); err != nil {
				t.Fatalf("delete with no record: %v", err)
			}
			record, err := json.Marshal(SessionResumeRecord{Floor: 1, StreamID: "a-stream-that-is-gone", Restart: "a cut restart"})
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if _, err := owner.publishStoredRaw(ctx, SessionResumeSubject(session), record, nil); err != nil {
				t.Fatalf("store the other stream's record: %v", err)
			}
		}},
		{name: "a cut restart wrote the record and the next listener cannot read it", readFault: func(string) error { return unreadable }, leave: func(t *testing.T, _ *Client, consumers *SessionConsumers, session string, filters []string) {
			restartWhoseCreateFails(t, consumers, session, filters)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			session := fmt.Sprintf("ses_gone_at_another_listener_%d", i)
			owner, consumers, filters, held := finishedRestartSession(t, session)
			row.leave(t, owner, consumers, session, filters)
			ctx := testwait.Context(t)
			if _, err := consumers.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
				t.Fatalf("control: the consumer of %s reads %v, want none", session, err)
			}
			next := anotherListener(t)
			if row.readFault != nil {
				next.pendingMu.Lock()
				next.recordReadFault = row.readFault
				next.pendingMu.Unlock()
				start, restarted := next.RestartAtFloor(ctx, session, filters)
				if !errors.Is(restarted, unreadable) || !foundGone(start) {
					t.Fatalf("the restart whose record read failed = %+v, %v; want %v, so that its relay tries again, and the consumer found gone, so that the relay counts the session without one", start, restarted, unreadable)
				}
				if _, err := next.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
					t.Fatalf("the consumer of %s reads %v after that restart, want none", session, err)
				}
				return
			}
			state, err := next.streamState(ctx)
			if err != nil {
				t.Fatalf("stream state: %v", err)
			}
			floor, recorded, err := next.resumeFloor(ctx, session, state.id)
			if err != nil {
				t.Fatalf("read the session's resume record: %v", err)
			}
			start, restarted := next.RestartAtFloor(ctx, session, filters)
			if !row.made {
				if !errors.Is(restarted, ErrSessionConsumerNotFound) || foundGone(start) {
					t.Fatalf("the restart = %+v, %v; want %v, which leaves the consumer to the session's next registration and is the relay's own find", start, restarted, ErrSessionConsumerNotFound)
				}
				if _, err := next.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
					t.Fatalf("the consumer of %s reads %v after the restart, want none", session, err)
				}
				return
			}
			if !recorded || floor == 0 {
				t.Fatalf("control: the cut restart left floor %d, held %t; want a floor above 0 of this stream, so that the start it gives is not the stream's first", floor, recorded)
			}
			if restarted != nil || !start.Created || start.StartSeq != floor+1 || !foundGone(start) {
				t.Fatalf("the restart = %+v, %v; want the consumer found gone and made at the record's floor %d plus 1", start, restarted, floor)
			}
			requireNext(t, pullSession(t, next, session), held, "the message the cut restart left unconfirmed")
		})
	}
}

func markCreateLostToARegistration(t *testing.T, session string) (*Client, *SessionConsumers, []string, uint64) {
	t.Helper()
	owner, consumers, filters, held := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, consumers, session, filters)
	ctx := testwait.Context(t)
	next, registering := anotherListener(t), anotherListener(t)
	var registered error
	var once sync.Once
	next.SetCreateFault(func(string) error {
		once.Do(func() { _, registered = registering.Ensure(ctx, session, filters, 1) })
		return nil
	})
	start, restarted := next.RestartAtFloor(ctx, session, filters)
	next.SetCreateFault(nil)
	if registered != nil {
		t.Fatalf("control: the registration at another listener: %v", registered)
	}
	if !errors.Is(restarted, jetstream.ErrConsumerExists) || !foundGone(start) {
		t.Fatalf("the restart whose create met the registration's consumer = %+v, %v; want %v, which its relay retries, with the consumer found gone", start, restarted, jetstream.ErrConsumerExists)
	}
	return owner, next, filters, held
}

func TestARestartThatLosesItsCreateFromAMarkToARegistrationKeepsTheRegistrationsConsumerOnItsRetry(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_create_lost_to_a_registration"
	owner, next, filters, held := markCreateLostToARegistration(t, session)
	ctx := testwait.Context(t)
	mark := lastResumeRecord(t, owner, session)
	retried, err := next.RestartAtFloor(ctx, session, filters)
	if err != nil || retried.Created {
		t.Fatalf("the retry = %+v, %v; want the registration's consumer kept", retried, err)
	}
	if record := lastResumeRecord(t, owner, session); mark.Restart == "" || record.Restart != mark.Restart || record.Floor != mark.Floor {
		t.Fatalf("the record after the retry = %+v; want the mark %+v left to the listener that wrote it", record, mark)
	}
	pull := pullSession(t, next, session)
	first, err := pull.Next(ctx)
	if err != nil || first.StreamSeq >= held {
		t.Fatalf("the first message = %d, %v; want the finished message before %d, which the registration's start 1 repeats", first.StreamSeq, err, held)
	}
	requireNext(t, pull, held, "the message the cut restart left unconfirmed, which the registration's consumer still holds")
}

func TestARestartThatMakesTheConsumerFromAnotherListenersMarkLeavesTheMarkToItsWriter(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_left_by_the_take_over"
	owner, cut, filters, held := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	ctx := testwait.Context(t)
	mark := lastResumeRecord(t, owner, session)
	if mark.Restart == "" {
		t.Fatalf("control: the cut restart left the record %+v; want a restart's mark", mark)
	}
	next := anotherListener(t)
	if start, err := next.RestartAtFloor(ctx, session, filters); err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("control: the take-over's restart = %+v, %v; want the consumer made from the mark at %d", start, err, held)
	}
	if record := lastResumeRecord(t, owner, session); record.Restart != mark.Restart || record.Floor != mark.Floor {
		t.Fatalf("the record after the take-over's create = %+v; want the mark %+v left, since the marking restart's delete can still come", record, mark)
	}
	if info := consumerInfo(t, next, session); !madeFromMark(info, mark.Restart) || info.Config.Metadata[restartMarkStreamMetadataKey] != mark.StreamID {
		t.Fatalf("the consumer made from the mark has the metadata %v; want the mark %q and its stream %q", info.Config.Metadata, mark.Restart, mark.StreamID)
	}
	pull := pullSession(t, next, session)
	if err := requireNext(t, pull, held, "the message the cut restart left unconfirmed").Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	finished := publishStored(t, owner, filters[0], "finished after the take-over")
	if err := requireNext(t, pull, finished, "a message the session finishes after the take-over").Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckPending(t, next, session, 0)
	if kept, err := cut.RestartAtFloor(ctx, session, filters); err != nil || kept.Created {
		t.Fatalf("the marking listener's next restart = %+v, %v; want the consumer made from its mark kept", kept, err)
	}
	if record := lastResumeRecord(t, owner, session); record.Restart != "" {
		t.Fatalf("the record after the marking listener's keep = %+v; want its mark taken back", record)
	}
	if _, err := next.delete(ctx, fixedName(t, session)); err != nil {
		t.Fatalf("remove the consumer with no resume record written: %v", err)
	}
	later := publishStored(t, owner, filters[0], "later")
	if _, err := next.Ensure(ctx, session, filters, finished+1); err != nil {
		t.Fatalf("the later create: %v", err)
	}
	requireNext(t, pullSession(t, next, session), later, "the later create, which hands no message the session finished after the take-over")
}

func TestAConsumerMadeFromAMarkOnAnotherStreamIsMadeAgainAtTheStreamsFirstMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_consumer_planned_on_another_stream"
	owner, cut, filters, held := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	ctx := testwait.Context(t)
	next := anotherListener(t)
	if start, err := next.RestartAtFloor(ctx, session, filters); err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("control: the take-over's restart = %+v, %v; want the consumer made from the mark at %d", start, err, held)
	}
	planned, err := owner.JS().ConsumerInfo(Stream, fixedName(t, session))
	if err != nil {
		t.Fatalf("read the consumer: %v", err)
	}
	planned.Config.Metadata = maps.Clone(planned.Config.Metadata)
	planned.Config.Metadata[restartMarkStreamMetadataKey] = "a-stream-made-again-since"
	if _, err := owner.JS().UpdateConsumer(Stream, &planned.Config); err != nil {
		t.Fatalf("name another stream as the one the create was planned on, as a create that reached a stream made again after its plan does: %v", err)
	}
	fresh := anotherListener(t)
	if start, kept, err := fresh.KeepListed(ctx, session, filters, consumerInfo(t, fresh, session)); err != nil || kept {
		t.Fatalf("KeepListed of the consumer planned on another stream = %+v, kept %t, %v; want not kept", start, kept, err)
	}
	state, err := fresh.streamState(ctx)
	if err != nil {
		t.Fatalf("stream state: %v", err)
	}
	start, err := fresh.RestartAtFloor(ctx, session, filters)
	if err != nil || !start.Created || start.StartSeq != state.firstStart() {
		t.Fatalf("the restart that finds the consumer planned on another stream = %+v, %v; want it made again at %d, the stream's first message", start, err, state.firstStart())
	}
	pull := pullSession(t, fresh, session)
	if first, err := pull.Next(ctx); err != nil || first.StreamSeq >= held {
		t.Fatalf("the first message = %d, %v; want the finished message before %d, which the stream's first start repeats", first.StreamSeq, err, held)
	}
	requireNext(t, pull, held, "the message the cut restart left unconfirmed")
}

func TestAKeepLeavesTheMarkOfARestartThatHasNotDeletedTheConsumerItKeeps(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_before_its_restarts_delete"
	owner, marking, filters, held := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, marking, session, filters)
	ctx := testwait.Context(t)
	reached, release := make(chan struct{}), make(chan struct{})
	reach, free := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	marked := make(chan error, 1)
	next := anotherListener(t)
	var once sync.Once
	var unconfirmed uint64
	next.pendingMu.Lock()
	next.recordReadFault = func(string) error {
		once.Do(func() {
			if _, err := marking.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("control: the marking listener's create of the consumer again: %v", err)
			}
			pull := pullSession(t, marking, session)
			if err := requireNext(t, pull, held, "the message the cut restart left unconfirmed").Ack(); err != nil {
				t.Fatalf("ack: %v", err)
			}
			unconfirmed = publishStored(t, owner, filters[0], "delivered and not yet confirmed")
			requireNext(t, pull, unconfirmed, "a message that awaits its ack, so that a change of filter makes the consumer again")
			pull.Stop()
			waitUntil(t, fmt.Sprintf("the ack floor of %s to reach %d, before the unconfirmed %d", session, held, unconfirmed), func() (bool, string) {
				floor := consumerInfo(t, marking, session).AckFloor.Stream
				return floor >= held && floor < unconfirmed, fmt.Sprintf("it stayed %d", floor)
			})
			waitForAckPending(t, marking, session, 1)
			waitUntil(t, "no pull request to wait, so that the other listener keeps the consumer", func() (bool, string) {
				info := consumerInfo(t, marking, session)
				return info.NumWaiting == 0, fmt.Sprintf("%d waiting", info.NumWaiting)
			})
			marking.SetDeleteSendFault(func(string) error { reach(); <-release; return nil })
			marking.SetCreateFault(func(string) error { return errors.New("the listener stopped before its create") })
			go func() {
				_, err := marking.RestartAtFloor(ctx, session, append(filters, "notifications.github.o.r.push"))
				marked <- err
			}()
			testwait.Receive(t, "the marking listener's next restart to write its mark and reach its delete", reached)
		})
		return nil
	}
	next.pendingMu.Unlock()
	start, restarted := next.RestartAtFloor(ctx, session, filters)
	if !errors.Is(restarted, jetstream.ErrConsumerExists) || !foundGone(start) {
		t.Fatalf("control: the restart that read the new mark = %+v, %v; want %v: the marking listener's consumer stands", start, restarted, jetstream.ErrConsumerExists)
	}
	if kept, err := next.RestartAtFloor(ctx, session, filters); err != nil || kept.Created {
		t.Fatalf("control: the retry = %+v, %v; want the marking listener's consumer kept", kept, err)
	}
	if record := lastResumeRecord(t, owner, session); record.Restart == "" {
		t.Fatalf("the record after the keep = %+v; want the mark of the restart that has not deleted the kept consumer yet", record)
	}
	free()
	if err := testwait.Receive(t, "the marking listener's restart to end", marked); err == nil {
		t.Fatal("control: the marking listener's restart ended with no error; want its create stopped")
	}
	mark := lastResumeRecord(t, owner, session)
	if mark.Restart == "" || mark.Floor < held || mark.Floor >= unconfirmed {
		t.Fatalf("control: the marking listener's stopped restart left the record %+v; want its mark at a floor from %d to before %d", mark, held, unconfirmed)
	}
	if made, err := anotherListener(t).RestartAtFloor(ctx, session, filters); err != nil || !made.Created || made.StartSeq != mark.Floor+1 {
		t.Fatalf("the restart after the marking listener stopped = %+v, %v; want the consumer made at the mark's floor %d plus 1", made, err, mark.Floor)
	}
}

func TestADeregistrationWritesOverACutRestartsMarkOnlyWhileTheMarkStands(t *testing.T) {
	t.Parallel()
	const session = "ses_deregistered_beside_a_mark_taken_back"
	owner, cut, filters, _ := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	ctx := testwait.Context(t)
	mark := lastResumeRecord(t, owner, session)
	next := anotherListener(t)
	var once sync.Once
	var takenBack error
	next.pendingMu.Lock()
	next.recordFault = func(string) error {
		once.Do(func() { takenBack = cut.putBackResumeRecord(ctx, session, restartRecord{mark: mark.Restart}) })
		return nil
	}
	next.pendingMu.Unlock()
	if _, err := next.Delete(ctx, session, nil); err != nil {
		t.Fatalf("the deregistration: %v", err)
	}
	if takenBack != nil {
		t.Fatalf("control: the cut restart's listener takes its mark back: %v", takenBack)
	}
	if record := lastResumeRecord(t, owner, session); record.StreamID != "" {
		t.Fatalf("the record after the deregistration = %+v; want the record the cut restart's listener put back after the deregistration read the mark %+v", record, mark)
	}
}

func TestADeregistrationReadsTheRecordAgainOnceWhereALaterMarkCameFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		marks         int
	}{
		{"a later mark before its first write", "ses_deregistered_under_one_later_mark", 1},
		{"a later mark before each write", "ses_deregistered_under_later_marks", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, cut, filters, held := finishedRestartSession(t, row.session)
			restartWhoseCreateFails(t, cut, row.session, filters)
			ctx := testwait.Context(t)
			name, _ := SessionConsumerName(row.session)
			marking, next := anotherListener(t), anotherListener(t)
			var writes int
			var marked error
			next.pendingMu.Lock()
			next.recordFault = func(string) error {
				writes++
				switch {
				case writes > 2:
					return errors.New("a third write of the deregistration's record")
				case writes <= row.marks:
					_, marked = marking.recordRestartFloor(ctx, row.session, name, replacedConsumer{floor: held}, consumerStart{})
					return marked
				}
				return nil
			}
			next.pendingMu.Unlock()
			deleted, err := next.Delete(ctx, row.session, nil)
			if marked != nil {
				t.Fatalf("control: another restart marks the record at floor %d: %v", held, marked)
			}
			record := lastResumeRecord(t, owner, row.session)
			if row.marks == 1 {
				if err != nil || deleted.Floor != held || record.Floor != held || record.Restart != "" {
					t.Fatalf("the deregistration after a later mark at floor %d = %+v, %v, record %+v; want that floor written over the later mark", held, deleted, err, record)
				}
				return
			}
			if !preconditionLost(err) || writes != 2 || record.Restart == "" {
				t.Fatalf("the deregistration under a later mark at each write = %+v, %v after %d writes, record %+v; want a lost precondition after 2 writes and the last mark left", deleted, err, writes, record)
			}
		})
	}
}

func TestARestartThatMakesTheConsumerFromAMarkStartsAStreamMadeAgainAtItsFirstMessage(t *testing.T) {
	t.Parallel()
	const session, newStream = "ses_mark_over_a_stream_made_again", "the-stream-made-again"
	owner, cut, filters, held := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	if mark := lastResumeRecord(t, owner, session); mark.Restart == "" || mark.Floor+1 != held {
		t.Fatalf("control: the cut restart left the record %+v; want a restart's mark at floor %d", mark, held-1)
	}
	next := anotherListener(t)
	var unseen uint64
	var madeAgain error
	var once sync.Once
	next.SetPromised(func(context.Context, string, ConsumerRead) (uint64, error) {
		once.Do(func() { unseen, madeAgain = makeStreamAgain(t, owner, newStream, filters[0]) })
		return 0, nil
	})
	start, err := next.RestartAtFloor(testwait.Context(t), session, filters)
	if madeAgain != nil || unseen == 0 {
		t.Fatalf("control: the stream made again after the mark was read and before the create was planned, with a message at %d: %v", unseen, madeAgain)
	}
	if err != nil || !start.Created || start.StartSeq != unseen {
		t.Fatalf("the restart from the mark = %+v, %v; want the consumer made at %d, the new stream's first message, and not at %d, the mark's floor plus 1 in the old stream", start, err, unseen, held)
	}
	requireNext(t, pullSession(t, next, session), unseen, "the new stream's first message, which the session never saw")
}

func makeStreamAgain(t *testing.T, owner *Client, streamID, subject string) (uint64, error) {
	t.Helper()
	info, err := owner.JS().StreamInfo(Stream)
	if err != nil {
		return 0, err
	}
	info.Config.Metadata = map[string]string{StreamIDMetadataKey: streamID}
	if err := owner.JS().DeleteStream(Stream); err != nil {
		return 0, err
	}
	if _, err := owner.JS().AddStream(&info.Config); err != nil {
		return 0, err
	}
	return publishStored(t, owner, subject, "stored in the stream made again"), nil
}

func TestAMarkingRestartKeepsTheConsumerAnotherListenerMadeFromItsMark(t *testing.T) {
	t.Parallel()
	const session = "ses_marking_restart_keeps_the_recovery"
	owner, marking, filters, held := finishedRestartSession(t, session)
	name := fixedName(t, session)
	ctx := testwait.Context(t)
	waitUntil(t, "no pull request to wait, so that the restart keeps the consumer and puts the held message back", func() (bool, string) {
		info := consumerInfo(t, marking, session)
		return info.NumWaiting == 0 && info.NumAckPending == 1, fmt.Sprintf("%d waiting, %d unconfirmed", info.NumWaiting, info.NumAckPending)
	})
	var removed sync.Once
	marking.SetRequeueHold(func(context.Context) error {
		var err error
		removed.Do(func() { err = owner.JS().DeleteConsumer(Stream, name) })
		return err
	})
	marking.SetCreateFault(func(string) error { return errors.New("the marking listener stopped before its create") })
	recovering := anotherListener(t)
	var recovered SessionConsumerStart
	var recoveredErr error
	var recovery sync.Once
	marking.SetInfoFault(func(string) error {
		if marking.heldRestartMark(name) != "" {
			recovery.Do(func() { recovered, recoveredErr = recovering.RestartAtFloor(ctx, session, filters) })
		}
		return nil
	})
	marked, markedErr := marking.RestartAtFloor(ctx, session, filters)
	if recoveredErr != nil || !recovered.Created || recovered.StartSeq != held {
		t.Fatalf("control: the other listener's restart between the mark and the marking restart's last read = %+v, %v; want the consumer made from the mark at %d", recovered, recoveredErr, held)
	}
	fresh := anotherListener(t)
	next, err := fresh.RestartAtFloor(ctx, session, filters)
	if err != nil || next.Created || !next.CreatedAt.Equal(recovered.CreatedAt) {
		t.Fatalf("the next holder's restart after the marking restart = %+v, %v; want the consumer made from the mark, at %s, kept with no registration", next, err, recovered.CreatedAt)
	}
	if markedErr != nil || marked.Created || !marked.CreatedAt.Equal(recovered.CreatedAt) {
		t.Fatalf("the marking restart whose last read found the consumer made from its mark = %+v, %v; want that consumer kept", marked, markedErr)
	}
	if record := lastResumeRecord(t, owner, session); record.Restart != "" {
		t.Fatalf("the record after both restarts = %+v; want the mark taken back by the marking listener's keep of the consumer made from it", record)
	}
	requireNext(t, pullSession(t, fresh, session), held, "the message the marking restart left unconfirmed")
}

func TestAStreamMadeAgainAfterACreateFromAMarkWasPlannedSkipsNoMessageOfTheNewStream(t *testing.T) {
	t.Parallel()
	const session, newStream = "ses_mark_stream_made_again_after_the_plan", "the-stream-made-again-after-the-plan"
	owner, cut, filters, held := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	if mark := lastResumeRecord(t, owner, session); mark.Restart == "" || mark.Floor+1 != held {
		t.Fatalf("control: the cut restart left the record %+v; want a restart's mark at floor %d", mark, held-1)
	}
	next := anotherListener(t)
	var unseen uint64
	var madeAgain error
	var once sync.Once
	next.SetCreateFault(func(string) error {
		once.Do(func() {
			if unseen, madeAgain = makeStreamAgain(t, owner, newStream, filters[0]); madeAgain == nil {
				for range held {
					publishStored(t, owner, filters[0], "stored in the stream made again after its first message")
				}
			}
		})
		return madeAgain
	})
	start, err := next.RestartAtFloor(testwait.Context(t), session, filters)
	if madeAgain != nil || unseen == 0 {
		t.Fatalf("control: the stream made again after the create was planned and before it was sent, with a message at %d: %v", unseen, madeAgain)
	}
	if err != nil || !start.Created || start.StartSeq != unseen || start.StreamID != newStream {
		t.Fatalf("the restart from the mark = %+v, %v; want the consumer made at %d, the first message of %q, and not at %d, the mark's floor plus 1 in the old stream", start, err, unseen, newStream, held)
	}
	requireNext(t, pullSession(t, next, session), unseen, "the first message of the stream made again, which the session never saw")
}

func TestARecoveryBetweenTheMarkingRestartsLastReadAndItsDeleteLeavesTheMark(t *testing.T) {
	t.Parallel()
	const session = "ses_recovered_between_the_last_read_and_the_delete"
	owner, marking, filters, held := finishedRestartSession(t, session)
	name := fixedName(t, session)
	ctx := testwait.Context(t)
	cut := errors.New("the marking restart was cut before its create")
	marking.SetCreateFault(func(string) error { return cut })
	recovering := anotherListener(t)
	var recovered SessionConsumerStart
	var recoveredErr error
	var reached bool
	marking.SetDeleteSendFault(func(string) error {
		reached = true
		if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
			return err
		}
		recovered, recoveredErr = recovering.RestartAtFloor(ctx, session, filters)
		return recoveredErr
	})
	_, err := marking.RestartAtFloor(ctx, session, append(filters, "notifications.github.o.r.push"))
	if !reached || recoveredErr != nil || !recovered.Created || recovered.StartSeq != held || !errors.Is(err, cut) {
		t.Fatalf("control: the consumer gone after the marking restart's last read, another listener's restart = %+v, %v, and the marking restart's error %v; want the consumer made from the mark at %d, then deleted by name, and the marking restart cut", recovered, recoveredErr, err, held)
	}
	if mark := lastResumeRecord(t, owner, session); mark.Restart == "" || mark.Floor+1 != held {
		t.Fatalf("the record after the recovery and the marking restart's delete = %+v; want the mark at floor %d left for the next restart", mark, held-1)
	}
	following := anotherListener(t)
	start, err := following.RestartAtFloor(ctx, session, filters)
	if err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("the next restart after the marking restart deleted the consumer made from its mark = %+v, %v; want the consumer made at %d with no registration", start, err, held)
	}
	requireNext(t, pullSession(t, following, session), held, "the message the marking restart left unconfirmed")
}

func TestARetryOfACreateFromAMarkReadsTheMarkAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		madeAgain     bool
	}{
		{"on the same stream", "ses_mark_create_tried_again", false},
		{"after the stream was made again", "ses_mark_create_tried_again_on_a_new_stream", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, cut, filters, held := finishedRestartSession(t, row.session)
			restartWhoseCreateFails(t, cut, row.session, filters)
			ctx := testwait.Context(t)
			mark := lastResumeRecord(t, owner, row.session)
			if mark.Restart == "" || mark.Floor+1 != held || held < 2 {
				t.Fatalf("control: the cut restart left the record %+v; want a restart's mark at floor %d above 0", mark, held-1)
			}
			recovering := anotherListener(t)
			recovering.SetPromised(func(context.Context, string, ConsumerRead) (uint64, error) { return 1, nil })
			failed := errors.New("the first create from the mark was not sent")
			recovering.SetCreateFault(func(string) error { return failed })
			if _, err := recovering.RestartAtFloor(ctx, row.session, filters); !errors.Is(err, failed) {
				t.Fatalf("control: the first restart from the mark = %v; want its create failed", err)
			}
			recovering.SetCreateFault(nil)
			if row.madeAgain {
				if _, err := makeStreamAgain(t, owner, "the-stream-made-again-before-the-retry", filters[0]); err != nil {
					t.Fatalf("make the stream again: %v", err)
				}
				start, err := recovering.RestartAtFloor(ctx, row.session, filters)
				if !errors.Is(err, ErrSessionConsumerNotFound) {
					t.Fatalf("the retry after the stream was made again = %+v, %v; want %v, since no mark of the old stream names a floor of the new one", start, err, ErrSessionConsumerNotFound)
				}
				if _, err := recovering.Info(ctx, row.session); !errors.Is(err, ErrSessionConsumerNotFound) {
					t.Fatalf("the consumer of %s reads %v after the retry, want none", row.session, err)
				}
				return
			}
			start, err := recovering.RestartAtFloor(ctx, row.session, filters)
			if err != nil || !start.Created || start.StartSeq != 1 {
				t.Fatalf("the retry = %+v, %v; want the consumer made at the promised start 1", start, err)
			}
			if info := consumerInfo(t, recovering, row.session); !madeFromMark(info, mark.Restart) || info.Config.Metadata[restartMarkStreamMetadataKey] != mark.StreamID {
				t.Fatalf("the consumer of the retry has the metadata %v; want the mark %q and its stream %q, read again for the retry", info.Config.Metadata, mark.Restart, mark.StreamID)
			}
			if record := lastResumeRecord(t, owner, row.session); record.Restart != mark.Restart || record.Floor != mark.Floor {
				t.Fatalf("the record after the retry = %+v; want the mark %+v left to the listener that wrote it", record, mark)
			}
		})
	}
}

func TestALostCreateFromAMarkLeavesNoStartAndReadsTheMarkAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_create_lost"
	owner, cut, filters, held := finishedRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	mark := lastResumeRecord(t, owner, session)
	if mark.Restart == "" || mark.Floor+1 != held {
		t.Fatalf("control: the cut restart left the record %+v; want a restart's mark at floor %d", mark, held-1)
	}
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	r := &lostRestart{relay: relay, fake: fake, consumers: sessionConsumersOn(relayedClient(t, relay, WithClock(fake), withLossAtOnce()), 0, nil)}
	r.consumers.ackWait = cut.ackWait
	r.loseCreateOf(t, session, "the restart from the mark", func(ctx context.Context) (SessionConsumerStart, error) {
		return r.consumers.RestartAtFloor(ctx, session, filters)
	})
	r.settles()
	start, err := r.consumers.RestartAtFloor(testwait.Context(t), session, filters)
	if err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("the restart after the lost create = %+v, %v; want the consumer made from the mark at %d", start, err, held)
	}
	if info := consumerInfo(t, cut, session); !madeFromMark(info, mark.Restart) || info.Config.Metadata[restartMarkStreamMetadataKey] != mark.StreamID {
		t.Fatalf("the consumer after the lost create has the metadata %v; want the mark %q and its stream %q, read again", info.Config.Metadata, mark.Restart, mark.StreamID)
	}
}
