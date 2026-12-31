package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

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

func requireMadeAgain(t *testing.T, consumers *SessionConsumers, session string, filters []string) {
	t.Helper()
	start, err := consumers.RestartAtFloor(testwait.Context(t), session, append(filters, "notifications.github.o.r.push"))
	if err != nil || !start.Created {
		t.Fatalf("control: RestartAtFloor = %+v, %v; want the consumer made again", start, err)
	}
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
			write := func() { _, written = consumers.recordResumeFloorAt(ctx, session, 0) }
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
	finished := publishStored(t, owner, filters[0], "finished")
	pull := pullSession(t, consumers, session)
	if err := requireNext(t, pull, finished, "a message the session finishes, so that the floor is above 0").Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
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
		once.Do(func() { _, written = other.recordResumeFloorAt(ctx, session, held-1) })
		return nil
	}
	requireMadeAgain(t, consumers, session, filters)
	if written != nil {
		t.Fatalf("write the deregistration's record: %v", written)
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
	if _, err := consumers.recordResumeFloorAt(ctx, session, 0); err != nil {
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

func TestARestartTakesBackOnlyItsOwnRecordAtASequenceTakenAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_record_sequence_taken_again"
	owner, consumers, filters, _ := heldRestartSession(t, session)
	ctx := testwait.Context(t)
	restartWhoseCreateFails(t, consumers, session, filters)
	if _, err := consumers.recordResumeFloorAt(ctx, session, 0); err != nil {
		t.Fatalf("record another listener's deregistration: %v", err)
	}
	stored, err := owner.LastStoredMessage(ctx, SessionResumeSubject(session))
	if err != nil {
		t.Fatalf("read the deregistration's record: %v", err)
	}
	name := fixedName(t, session)
	consumers.pendingMu.Lock()
	record, ok := consumers.restartRecords[name]
	record.at = stored.Sequence
	consumers.restartRecords[name] = record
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

func TestADeregistrationThatFindsTheConsumerGoneWritesItsOwnRecordOverACutRestartsMark(t *testing.T) {
	t.Parallel()
	const session = "ses_deregistered_after_a_cut_restart"
	owner, cut, filters, _ := heldRestartSession(t, session)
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
			owner, consumers, filters, held := heldRestartSession(t, session)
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
				if !errors.Is(restarted, unreadable) || !start.FoundGone {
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
				if !errors.Is(restarted, ErrSessionConsumerNotFound) || start.FoundGone {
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
			if restarted != nil || !start.Created || start.StartSeq != floor+1 || !start.FoundGone {
				t.Fatalf("the restart = %+v, %v; want the consumer found gone and made at the record's floor %d plus 1", start, restarted, floor)
			}
			requireNext(t, pullSession(t, next, session), held, "the message the cut restart left unconfirmed")
		})
	}
}

func markCreateLostToARegistration(t *testing.T, session string) (*Client, *SessionConsumers, []string, uint64) {
	t.Helper()
	owner, consumers, filters, held := heldRestartSession(t, session)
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
	if !errors.Is(restarted, jetstream.ErrConsumerExists) || !start.FoundGone {
		t.Fatalf("the restart whose create met the registration's consumer = %+v, %v; want %v, which its relay retries, with the consumer found gone", start, restarted, jetstream.ErrConsumerExists)
	}
	return owner, next, filters, held
}

func TestARestartThatLosesItsCreateFromAMarkToARegistrationKeepsTheRegistrationsConsumerOnItsRetry(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_create_lost_to_a_registration"
	owner, next, filters, held := markCreateLostToARegistration(t, session)
	ctx := testwait.Context(t)
	retried, err := next.RestartAtFloor(ctx, session, filters)
	if err != nil || retried.Created {
		t.Fatalf("the retry = %+v, %v; want the registration's consumer kept", retried, err)
	}
	if record := lastResumeRecord(t, owner, session); record.Restart != "" {
		t.Fatalf("the record after the retry = %+v; want the mark taken back by the retry's keep of the consumer", record)
	}
	pull := pullSession(t, next, session)
	first, err := pull.Next(ctx)
	if err != nil || first.StreamSeq >= held {
		t.Fatalf("the first message = %d, %v; want the finished message before %d, which the registration's start 1 repeats", first.StreamSeq, err, held)
	}
	requireNext(t, pull, held, "the message the cut restart left unconfirmed, which the registration's consumer still holds")
}

func TestARestartThatMakesTheConsumerFromAnotherListenersMarkTakesTheMarkBack(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_taken_back_by_the_take_over"
	owner, cut, filters, held := heldRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	ctx := testwait.Context(t)
	if mark := lastResumeRecord(t, owner, session); mark.Restart == "" {
		t.Fatalf("control: the cut restart left the record %+v; want a restart's mark", mark)
	}
	next := anotherListener(t)
	if start, err := next.RestartAtFloor(ctx, session, filters); err != nil || !start.Created {
		t.Fatalf("control: the take-over's restart = %+v, %v; want the consumer made from the mark", start, err)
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
	if _, err := next.delete(ctx, fixedName(t, session)); err != nil {
		t.Fatalf("remove the consumer with no resume record written: %v", err)
	}
	later := publishStored(t, owner, filters[0], "later")
	if _, err := next.Ensure(ctx, session, filters, finished+1); err != nil {
		t.Fatalf("the later create: %v", err)
	}
	requireNext(t, pullSession(t, next, session), later, "the later create, which hands no message the session finished after the take-over")
}

func TestKeepListedLeavesTheConsumerOfAListenerThatHoldsAnotherListenersMark(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_held_under_a_listed_keep"
	_, next, filters, _ := markCreateLostToARegistration(t, session)
	ctx := testwait.Context(t)
	info, err := next.Info(ctx, session)
	if err != nil {
		t.Fatalf("read the registration's consumer: %v", err)
	}
	if start, kept, err := next.KeepListed(ctx, session, filters, info); err != nil || kept {
		t.Fatalf("KeepListed while the listener holds the mark its failed create read = %+v, kept %t, %v; want not kept, so that the restart's keep decides on the mark", start, kept, err)
	}
}

func TestAKeepLeavesTheMarkOfARestartThatHasNotDeletedTheConsumerItKeeps(t *testing.T) {
	t.Parallel()
	const session = "ses_mark_before_its_restarts_delete"
	owner, marking, filters, held := heldRestartSession(t, session)
	restartWhoseCreateFails(t, marking, session, filters)
	ctx := testwait.Context(t)
	reached, release := make(chan struct{}), make(chan struct{})
	reach, free := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	marked := make(chan error, 1)
	next := anotherListener(t)
	var once sync.Once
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
			unconfirmed := publishStored(t, owner, filters[0], "delivered and not yet confirmed")
			requireNext(t, pull, unconfirmed, "a message that awaits its ack, so that a change of filter makes the consumer again")
			pull.Stop()
			waitForAckFloor(t, marking, session, held)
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
	if !errors.Is(restarted, jetstream.ErrConsumerExists) || !start.FoundGone {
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
	if made, err := anotherListener(t).RestartAtFloor(ctx, session, filters); err != nil || !made.Created || made.StartSeq != held+1 {
		t.Fatalf("the restart after the marking listener stopped = %+v, %v; want the consumer made at the mark's floor %d plus 1", made, err, held)
	}
}

func TestADeregistrationWritesOverACutRestartsMarkOnlyWhileTheMarkStands(t *testing.T) {
	t.Parallel()
	const session = "ses_deregistered_beside_a_mark_taken_back"
	owner, cut, filters, _ := heldRestartSession(t, session)
	restartWhoseCreateFails(t, cut, session, filters)
	ctx := testwait.Context(t)
	mark := lastResumeRecord(t, owner, session)
	next := anotherListener(t)
	var once sync.Once
	var takenBack error
	next.pendingMu.Lock()
	next.recordFault = func(string) error {
		once.Do(func() { _, takenBack = cut.putBackResumeRecord(ctx, session, restartRecord{mark: mark.Restart}) })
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
			owner, cut, filters, held := heldRestartSession(t, row.session)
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
					_, marked = marking.recordRestartFloor(ctx, row.session, name, held, nil, false, "")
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

func clusterSessionConsumers(t *testing.T, cluster *testnats.Cluster) (*Client, *SessionConsumers) {
	t.Helper()
	owner := startOnCluster(t, cluster, answered(t, WithReplicas(3))...)
	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return owner, consumers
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

func pullOnACluster(t *testing.T, consumers *SessionConsumers, sessionID string) *SessionPull {
	t.Helper()
	testnats.AwaitConsumerCopies(t, consumers.client.JS(), Stream, fixedName(t, sessionID), 3)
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
