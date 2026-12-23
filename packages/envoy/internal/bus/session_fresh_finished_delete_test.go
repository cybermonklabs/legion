package bus

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// toldSessions is the hook a row hands SetDeleteFinished: the sessions it was told of, in order.
type toldSessions struct {
	mu       sync.Mutex
	sessions []string
}

func (s *toldSessions) finished(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = append(s.sessions, sessionID)
}

func (s *toldSessions) told() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sessions)
}

// openFreshDelete creates session's consumer on filters and leaves its delete open, as a Delete
// whose request never reached the server leaves it: its floor recorded, the consumer standing. It
// answers the consumer's name and its info, read before the delete.
func openFreshDelete(t *testing.T, consumers *SessionConsumers, store *consumernames.KVStore, session string, filters []string) (string, *jetstream.ConsumerInfo) {
	t.Helper()
	ctx := testwait.Context(t)
	var created SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		created, err = consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil || !created.Created {
		t.Fatalf("Ensure = %+v, %v; want the session's consumer created", created, err)
	}
	info := consumerInfo(t, consumers, session)
	consumers.SetDeleteSendFault(func(consumer string) error {
		if consumer == created.Name {
			return errors.New("the delete's request was lost")
		}
		return nil
	})
	_, err := consumers.Delete(ctx, session, nil)
	consumers.SetDeleteSendFault(nil)
	if !errors.Is(err, errDeleteUnanswered) {
		t.Fatalf("the Delete whose request was lost = %v, want %v", err, errDeleteUnanswered)
	}
	if record := selectionRecord(t, store, session); record.Op == nil || record.Op.Kind != consumernames.OpDelete || record.Op.Old != created.Name {
		t.Fatalf("record after the lost delete %+v, want the delete of %s open", record, created.Name)
	}
	return created.Name, info
}

// freshCall is a call of the session consumers a listener makes, on session's consumer created on
// filters as info read it.
type freshCall struct {
	name string
	call func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, info *jetstream.ConsumerInfo) error
}

// finishingFreshCalls is every call of the session consumers but Delete whose selection step
// settles the session's record, and so finishes a delete an earlier call left open.
var finishingFreshCalls = []freshCall{
	{"Info", func(ctx context.Context, consumers *SessionConsumers, session string, _ []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.Info(ctx, session)
		return err
	}},
	{"UpdateFilter", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		return consumers.UpdateFilter(ctx, session, filters)
	}},
	{"RestartAtFloor", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.RestartAtFloor(ctx, session, filters)
		return err
	}},
	{"RestartAtFloorDroppingRequests", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.RestartAtFloorDroppingRequests(ctx, session, filters)
		return err
	}},
	{"KeepListed", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, info *jetstream.ConsumerInfo) error {
		_, _, err := consumers.KeepListed(ctx, session, filters, info)
		return err
	}},
	{"Ensure", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.Ensure(ctx, session, filters, 0)
		return err
	}},
	{"EnsureAfterStop", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.EnsureAfterStop(ctx, session, filters, 0)
		return err
	}},
	{"Prepare", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		_, _, err := consumers.Prepare(ctx, session, filters, 0, 0, false)
		return err
	}},
	{"CleanRetired", func(ctx context.Context, consumers *SessionConsumers, session string, _ []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.CleanRetired(ctx, session)
		return err
	}},
}

// Every fresh call but Delete whose selection step finishes a delete an earlier call left open, a
// delete the server accepted, tells the hook SetDeleteFinished set of the session once, whatever it
// answers after: Info and UpdateFilter, which then find no current, each restart, which finds none
// either, KeepListed, which keeps nothing, each create, which makes a fresh current, and
// CleanRetired. The same call again finishes nothing and tells nothing. Delete answers that delete
// as its own and tells the hook nothing, so the listener decides it once, from its own answer.
func TestEveryFreshCallButDeleteTellsOfTheDeleteItsSelectionFinished(t *testing.T) {
	t.Parallel()
	const session = "ses_fresh_finished"
	filters := []string{contracts.LegacyAgentSubject(session)}
	for _, c := range finishingFreshCalls {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers, store := freshSessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			var told toldSessions
			consumers.SetDeleteFinished(told.finished)
			name, info := openFreshDelete(t, consumers, store, session, filters)
			call := func() error {
				return madeAgainOnceBack(ctx, func() error { return c.call(ctx, consumers, session, filters, info) })
			}
			err := call()
			if got := told.told(); !slices.Equal(got, []string{session}) {
				t.Fatalf("after %s, which answered %v, the hook was told of %v; want %s once", c.name, err, got, session)
			}
			if _, err := owner.JS().ConsumerInfo(Stream, name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
				t.Fatalf("the consumer %s whose delete was left open: %v, want it deleted", name, err)
			}
			err = call()
			if got := told.told(); !slices.Equal(got, []string{session}) {
				t.Fatalf("after a second %s, which answered %v, the hook was told of %v; want %s once", c.name, err, got, session)
			}
		})
	}
	t.Run("control: Delete answers it as its own", func(t *testing.T) {
		t.Parallel()
		_, consumers, store := freshSessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		var told toldSessions
		consumers.SetDeleteFinished(told.finished)
		openFreshDelete(t, consumers, store, session, filters)
		var deleted SessionConsumerDelete
		if err := madeAgainOnceBack(ctx, func() (err error) {
			deleted, err = consumers.Delete(ctx, session, nil)
			return err
		}); err != nil || !deleted.Deleted {
			t.Fatalf("Delete = %+v, %v; want the delete its selection finished answered as its own", deleted, err)
		}
		if got := told.told(); len(got) != 0 {
			t.Fatalf("after Delete the hook was told of %v; want none", got)
		}
	})
	t.Run("a delete finished before the hook is set", func(t *testing.T) {
		t.Parallel()
		_, consumers, store := freshSessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		openFreshDelete(t, consumers, store, session, filters)
		if _, err := consumers.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("Info = %v, want %v once the delete was finished", err, ErrSessionConsumerNotFound)
		}
		var told toldSessions
		consumers.SetDeleteFinished(told.finished)
		if got := told.told(); !slices.Equal(got, []string{session}) {
			t.Fatalf("once set, the hook was told of %v; want %s once", got, session)
		}
		var again toldSessions
		consumers.SetDeleteFinished(again.finished)
		if got := again.told(); len(got) != 0 {
			t.Fatalf("a hook set after that was told of %v; want none", got)
		}
	})
	t.Run("control: a delete that finds the consumer gone", func(t *testing.T) {
		t.Parallel()
		owner, consumers, store := freshSessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		var told toldSessions
		consumers.SetDeleteFinished(told.finished)
		name, _ := openFreshDelete(t, consumers, store, session, filters)
		if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
			t.Fatal(err)
		}
		if _, err := consumers.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("Info = %v, want %v", err, ErrSessionConsumerNotFound)
		}
		if got := told.told(); len(got) != 0 {
			t.Fatalf("the hook was told of %v for a consumer the server no longer held; want none", got)
		}
	})
}
