//go:build testhooks

package bus

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestADroppedPendingStartPastTheEndRecordsTheSequenceBeforeTheStreamsFirst(t *testing.T) {
	t.Parallel()
	deletePastEndRecordsTheSequenceBeforeTheStreamsFirst(t, "ses_dropped_past_end", 1, func(t *testing.T, consumers *SessionConsumers, session string, filters []string) uint64 {
		t.Helper()
		ctx := testwait.Context(t)
		name, _ := SessionConsumerName(session)
		consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
		err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.RestartAtFloor(ctx, session, filters)
			return err
		})
		consumers.SetCreateFault(nil)
		if err == nil {
			t.Fatal("RestartAtFloor whose create faulted reported no error")
		}
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Info(ctx, session)
			return err
		}); !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("the consumer's info after the faulted restart = %v, want ErrSessionConsumerNotFound: the restart deleted it", err)
		}
		pending, ok := consumers.pendingStart(name)
		if !ok {
			t.Fatal("the restart whose create faulted left no pending start, so the delete below would record nothing")
		}
		var deleted SessionConsumerDelete
		if err := madeAgainOnceBack(ctx, func() (err error) {
			deleted, err = consumers.Delete(ctx, session, nil)
			return err
		}); err != nil {
			t.Fatalf("the delete that found no consumer: %v", err)
		}
		if deleted.Deleted || deleted.Owed != 0 {
			t.Errorf("the delete that found no consumer answered %+v, want nothing deleted and nothing owed", deleted)
		}
		if start, ok := consumers.pendingStart(name); ok {
			t.Errorf("the pending start after the delete is %d, want none: the next create would undo the delete", start)
		}
		t.Logf("the restart left the pending start %d, past the stream's end, and the delete that found no consumer recorded the floor %d for the sequence before it", pending, deleted.Floor)
		return deleted.Floor
	})
}
