package bus

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A fixed-mode restart of a consumer past the stream's end whose delete landed with its answer
// lost ends with ErrRepairWaitNotRun and logs the line naming the session and the cause. The
// restart that then finds the consumer missing creates nothing while that delete's wait has not
// run, though the repair left its start pending; a registration's Ensure, which reads no claim,
// creates the consumer and logs ensure_under_reservation.
//
// Its control is a restart that creates a missing consumer at its pending start without reading the
// claims first: the second restart creates it at once.
func TestARestartPastTheEndWhoseDeleteWentUnansweredCreatesNothingWhileItsWaitStands(t *testing.T) {
	t.Parallel()
	owner, consumers, logs := sessionConsumersLogging(t)
	const session = "ses_wired_unanswered"
	subjects := []string{contracts.LegacyAgentSubject(session)}
	for i := range 3 {
		publishStored(t, owner, contracts.LegacyAgentSubject(session+"_bystander"), fmt.Sprintf("bystander %d", i))
	}
	createAsAnEarlierBuild(t, consumers, session, subjects, pastTheEnd)
	ctx := testwait.Context(t)
	pastEnd, err := owner.JS().ConsumerInfo(Stream, fixedName(t, session), nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the consumer past the end: %v", err)
	}
	consumers.SetDeleteAnswerFault(func(string) error { return errors.New("the delete's answer was lost") })
	err = madeAgainOnceBack(ctx, func() error {
		_, err := consumers.RestartAtFloor(ctx, session, subjects)
		return err
	})
	consumers.SetDeleteAnswerFault(nil)
	requireCause(t, err, ErrRepairWaitNotRun, "the restart whose delete's answer was lost")
	requireOneLine(t, logs, "WARN", "session consumer past the stream's end not repaired; the restart ends and reads again", session,
		map[string]any{"cause": ErrRepairWaitNotRun.Error(), "claim": repairKey(session, pastEnd.Created)})

	err = madeAgainOnceBack(ctx, func() error {
		_, err := consumers.RestartAtFloor(ctx, session, subjects)
		return err
	})
	requireCause(t, err, ErrRepairWaitNotRun, "the restart that finds the consumer missing while the delete's wait stands")
	if _, err := owner.JS().ConsumerInfo(Stream, fixedName(t, session), nats.Context(ctx)); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("the session's consumer after the second restart = %v, want none: a restart creates nothing while a reserved delete may still land", err)
	}

	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, subjects, 0)
		return err
	}); err != nil || !start.Created {
		t.Fatalf("Ensure of the missing consumer = %+v, %v; want it created", start, err)
	}
	const line = "session consumer created while a repair claim of the session reserves a delete"
	testwait.Until(t, "the WARN line of an Ensure under a reservation", func() ([]map[string]any, bool) {
		lines := sessionLines(t, logs, line, session)
		return lines, len(lines) == 1 && lines[0]["case"] == "ensure_under_reservation"
	})
}

// A pull whose consumer is deleted under it ends with ErrSessionConsumerDeleted, naming the consumer
// and carrying the creation time its SessionConsumers answered when it created the consumer, which
// the relay reads the session's repair claims against.
//
// Its control is a pull that answers the consumer-deleted status as any other: the error is not a
// SessionConsumerDeletedError.
func TestAPullWhoseConsumerIsDeletedEndsCarryingItsCreationTime(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const session = "ses_wired_deleted"
	subjects := []string{contracts.LegacyAgentSubject(session)}
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, subjects, 0)
		return err
	}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	name := fixedName(t, session)
	created, err := owner.JS().ConsumerInfo(Stream, name, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the consumer: %v", err)
	}
	pull := pullSession(t, consumers, session)
	testwait.Until(t, "the pull's request to wait at the server", func() (int, bool) {
		info, err := owner.JS().ConsumerInfo(Stream, name, nats.Context(ctx))
		if err != nil {
			return -1, false
		}
		return info.NumWaiting, info.NumWaiting > 0
	})
	if err := owner.JS().DeleteConsumer(Stream, name, nats.Context(ctx)); err != nil {
		t.Fatalf("delete the consumer under the pull: %v", err)
	}
	_, err = pull.Next(ctx)
	var deleted *SessionConsumerDeletedError
	if !errors.As(err, &deleted) || !errors.Is(err, ErrSessionConsumerDeleted) || deleted.Consumer != name || !deleted.Created.Equal(created.Created) {
		t.Fatalf("the pull's end after its consumer was deleted = %v (%+v), want ErrSessionConsumerDeleted naming %s created at %s", err, deleted, name, created.Created)
	}
}
