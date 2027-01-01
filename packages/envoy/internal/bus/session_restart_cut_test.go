//go:build testhooks

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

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

func anotherListener(t *testing.T) *SessionConsumers {
	t.Helper()
	consumers, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect another listener: %v", err)
	}
	t.Cleanup(consumers.Close)
	return consumers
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

func TestARestartCutBetweenItsDeleteAndItsCreateIsFinishedByAnotherListenersRestart(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name                                           string
		registers, deregisters, overwritten, takenOver bool
	}{
		{name: "with no registration"},
		{name: "beside a registration that creates the consumer first", registers: true},
		{name: "not after a deregistration", deregisters: true},
		{name: "not over a record written before the deregistration closes it", deregisters: true, overwritten: true},
		{name: "not from a start read by a restart whose create failed, past a later deregistration", takenOver: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			session := fmt.Sprintf("ses_restart_finished_elsewhere_%d", i)
			owner, stopping, filters, held := heldRestartSession(t, session)
			ctx := testwait.Context(t)
			if _, err := stopping.recordResumeFloorAt(ctx, session, held, time.Time{}); err != nil {
				t.Fatalf("record the floor the restart covers: %v", err)
			}
			next := append(filters, "notifications.github.o.r.push")
			term, stop := context.WithCancel(ctx)
			defer stop()
			stopping.SetDeleteAnswerFault(func(string) error { stop(); return nil })
			if _, err := stopping.RestartAtFloor(term, session, next); !errors.Is(err, context.Canceled) {
				t.Fatalf("control: the restart cut at its delete's answer = %v; want its term's cancellation", err)
			}
			stopping.Close()
			following, registering := anotherListener(t), anotherListener(t)
			if _, err := following.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
				t.Fatalf("control: the consumer after the cut restart: %v; want none", err)
			}
			requireResumeFloor(t, following, session, 0, true)
			if row.deregisters {
				want := uint64(0)
				if row.overwritten {
					want = held
					var once sync.Once
					following.recordFault = func(string) error {
						once.Do(func() {
							if _, err := registering.recordResumeFloorAt(ctx, session, held, time.Time{}); err != nil {
								t.Errorf("control: the record written before the deregistration's: %v", err)
							}
						})
						return nil
					}
				}
				if _, err := following.Delete(ctx, session, nil); err != nil {
					t.Fatalf("the deregistration's delete: %v", err)
				}
				if start, err := registering.RestartAtFloor(ctx, session, next); !errors.Is(err, ErrSessionConsumerNotFound) {
					t.Fatalf("a restart after the deregistration = %+v, %v; want no consumer made again", start, err)
				}
				requireResumeFloor(t, following, session, want, true)
				return
			}
			if row.takenOver {
				restartWhoseCreateFails(t, following, session, filters)
				if _, err := registering.Ensure(ctx, session, filters, 0); err != nil {
					t.Fatalf("the registration at another listener: %v", err)
				}
				pull := pullSession(t, registering, session)
				if err := requireNext(t, pull, held, "the message the cut restart left unanswered").Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
				finished := publishStored(t, owner, filters[0], "finished")
				if err := requireNext(t, pull, finished, "a message the session finishes at the other listener").Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
				pull.Stop()
				waitForAckPending(t, registering, session, 0)
				if deleted, err := registering.Delete(ctx, session, nil); err != nil || deleted.Floor != finished {
					t.Fatalf("control: the deregistration at the other listener = %+v, %v; want floor %d", deleted, err, finished)
				}
				if start, err := following.Ensure(ctx, session, filters, 0); err != nil || start.StartSeq != finished+1 {
					t.Fatalf("the next registration at the listener whose restart's create failed = %+v, %v; want start %d, past the deregistration's floor", start, err, finished+1)
				}
				return
			}
			var registered error
			if row.registers {
				var once sync.Once
				following.SetCreateFault(func(string) error {
					once.Do(func() { _, registered = registering.Ensure(ctx, session, filters, 0) })
					return nil
				})
			}
			start, err := following.RestartAtFloor(ctx, session, next)
			if err != nil || registered != nil || start.Created == row.registers {
				t.Fatalf("the next listener's restart = %+v, %v, beside registration %t (%v); want the cut restart finished", start, err, row.registers, registered)
			}
			requireNext(t, pullSession(t, following, session), held, "the message the cut restart left unanswered")
			requireResumeFloor(t, following, session, held, true)
		})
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
	for _, row := range []struct {
		name, session string
		again         func(consumers *SessionConsumers) func(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error)
	}{
		{"by the relay's next restart", "ses_loss_create_lost_restart", func(consumers *SessionConsumers) func(context.Context, string, []string) (SessionConsumerStart, error) {
			return consumers.RestartAtFloor
		}},
		{"by a registration", "ses_loss_create_lost_registration", func(consumers *SessionConsumers) func(context.Context, string, []string) (SessionConsumerStart, error) {
			return func(ctx context.Context, sessionID string, subjects []string) (SessionConsumerStart, error) {
				return consumers.Ensure(ctx, sessionID, subjects, 0)
			}
		}},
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

			fake.Set(fake.Now().Add(unansweredCreateSettles))
			start, err := row.again(consumers)(testwait.Context(t), row.session, filters)
			if err != nil || !start.Created || start.StartSeq != first {
				t.Fatalf("the start after the lost create = %+v, %v; want the consumer made at the stream's first message %d", start, err, first)
			}
			if !start.Clamped {
				t.Errorf("the start after the lost create = %+v; want it told as a start after a loss, since nobody has told the session of the one before", start)
			}
		})
	}
}

func TestAStartReadFromAnotherListenersRecordIsNotKeptWhenItsCreateIsLost(t *testing.T) {
	t.Parallel()
	const session = "ses_open_record_create_lost"
	_, stopping, filters, held := heldRestartSession(t, session)
	ctx := testwait.Context(t)
	if _, err := stopping.recordResumeFloorAt(ctx, session, held, time.Time{}); err != nil {
		t.Fatalf("record the floor the restart covers: %v", err)
	}
	next := append(filters, "notifications.github.o.r.push")
	term, stop := context.WithCancel(ctx)
	defer stop()
	stopping.SetDeleteAnswerFault(func(string) error { stop(); return nil })
	if _, err := stopping.RestartAtFloor(term, session, next); !errors.Is(err, context.Canceled) {
		t.Fatalf("control: the restart cut at its delete's answer = %v; want its term's cancellation", err)
	}
	stopping.Close()

	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	following := sessionConsumersOn(relayedClient(t, relay, WithClock(fake), withLossAtOnce()), 0, nil)
	following.ackWait, following.pastEndWait = stopping.ackWait, -1
	relay.Arm(1)
	began := fake.Now()
	bound, cancel := clock.WithShownTimeout(fake, ctx, restartTimeLimit)
	defer cancel()
	lost := runCall(func() (SessionConsumerStart, error) { return following.RestartAtFloor(bound, session, next) })
	awaitSent(t, relay, 1, "the create from the other listener's record, which no server answers")
	moveTo(t, fake, began.Add(restartTimeLimit), "the restart's bound")
	if start, err := lost.await(t, "the restart to end at its bound"); !errors.Is(err, context.DeadlineExceeded) || !following.CreateUnderWay(session) {
		t.Fatalf("control: the restart, whose create no server answers, = %+v, %v, under way %t; want its deadline and the create under way", start, err, following.CreateUnderWay(session))
	}

	if _, err := anotherListener(t).Delete(ctx, session, nil); err != nil {
		t.Fatalf("the deregistration at another listener: %v", err)
	}
	fake.Set(fake.Now().Add(unansweredCreateSettles))
	if start, err := following.RestartAtFloor(ctx, session, next); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the next restart at the listener whose create was lost = %+v, %v; want no consumer made again after the deregistration", start, err)
	}
}

func TestALostRegistrationCreateAfterAFailedRestartFromAnOpenRecordKeepsItsStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		earlier       bool
		deregistered  bool
	}{
		{name: "the registration asks for a start below the record's floor", session: "ses_rv_open_earlier", earlier: true},
		{name: "a deregistration elsewhere closed the record before the session registered again", session: "ses_rv_open_closed", deregistered: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			session := row.session
			owner, stopping := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			filters := []string{contracts.LegacyAgentSubject(session)}
			if _, err := stopping.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			first := publishStored(t, owner, filters[0], "first")
			pull := pullSession(t, stopping, session)
			if err := requireNext(t, pull, first, "the first message").Ack(); err != nil {
				t.Fatalf("ack: %v", err)
			}
			pull.Stop()
			waitForAckPending(t, stopping, session, 0)
			held := holdOneUnderAWaitingPull(t, owner, stopping, session, filters[0])
			next := append(filters, "notifications.github.o.r.push")
			term, stop := context.WithCancel(ctx)
			defer stop()
			stopping.SetDeleteAnswerFault(func(string) error { stop(); return nil })
			if _, err := stopping.RestartAtFloor(term, session, next); !errors.Is(err, context.Canceled) {
				t.Fatalf("control: the restart cut at its delete's answer = %v", err)
			}
			stopping.Close()

			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, session)))
			fake := clocktest.New(time.Now())
			following := sessionConsumersOn(relayedClient(t, relay, WithClock(fake), withLossAtOnce()), 0, nil)
			following.ackWait, following.pastEndWait = stopping.ackWait, -1
			following.SetCreateFault(func(string) error { return errors.New("the create was refused") })
			if start, err := following.RestartAtFloor(ctx, session, next); err == nil {
				t.Fatalf("control: the restart whose create is refused = %+v, want an error", start)
			}
			following.SetCreateFault(nil)
			if row.deregistered {
				if _, err := anotherListener(t).Delete(ctx, session, nil); err != nil {
					t.Fatalf("the deregistration at another listener: %v", err)
				}
			}

			asked := uint64(0)
			if row.earlier {
				asked = first
			}
			_, create, err := following.Prepare(ctx, session, next, asked, 0, false)
			if err != nil || create == nil {
				t.Fatalf("control: the registration's plan = %+v, %v", create, err)
			}
			told := create.Start.StartSeq
			t.Logf("first %d, held %d, the registration is told start %d", first, held, told)
			relay.Arm(1)
			began := fake.Now()
			bound, cancel := clock.WithShownTimeout(fake, ctx, restartTimeLimit)
			defer cancel()
			lost := runCall(func() (SessionConsumerStart, error) { return create.Send(bound) })
			awaitSent(t, relay, 1, "the registration's create, which no server answers")
			moveTo(t, fake, began.Add(restartTimeLimit), "the registration's bound")
			if start, err := lost.await(t, "the create to end at its bound"); !errors.Is(err, context.DeadlineExceeded) || !following.CreateUnderWay(session) {
				t.Fatalf("control: the create = %+v, %v, under way %t", start, err, following.CreateUnderWay(session))
			}

			fake.Set(fake.Now().Add(unansweredCreateSettles))
			start, err := following.RestartAtFloor(ctx, session, next)
			if err != nil || !start.Created || start.StartSeq != told {
				t.Fatalf("the restart after the registration's lost create = created %t, start %d, %v; want the consumer made at %d, the start that the registration was told", start.Created, start.StartSeq, err, told)
			}
			requireNext(t, pullSession(t, following, session), told, "the message at the start that the registration was told")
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
		unanswered := try.Err() != nil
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
