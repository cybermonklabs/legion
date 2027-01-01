//go:build testhooks

package bus

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type toldDelete struct {
	session string
	owed    uint64
}

type toldDeletes struct {
	mu      sync.Mutex
	deletes []toldDelete
}

func (s *toldDeletes) finished(sessionID string, owed uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletes = append(s.deletes, toldDelete{session: sessionID, owed: owed})
}

func (s *toldDeletes) told() []toldDelete {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.deletes)
}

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

type freshCall struct {
	name string
	call func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, info *jetstream.ConsumerInfo) error
}

var finishingFreshCalls = []freshCall{
	{"Info", func(ctx context.Context, consumers *SessionConsumers, session string, _ []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.Info(ctx, session)
		return err
	}},
	{"UpdateFilter", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.UpdateFilter(ctx, session, filters)
		return err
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
	{"EnsurePlaced", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.EnsurePlaced(ctx, session, filters)
		return err
	}},
	{"PrepareAt", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string, _ *jetstream.ConsumerInfo) error {
		_, _, err := consumers.PrepareAt(ctx, session, filters, 0, false, AtOwnStart)
		return err
	}},
	{"CleanRetired", func(ctx context.Context, consumers *SessionConsumers, session string, _ []string, _ *jetstream.ConsumerInfo) error {
		_, err := consumers.CleanRetired(ctx, session)
		return err
	}},
	{"Client.SessionReadFloor", func(ctx context.Context, consumers *SessionConsumers, session string, _ []string, _ *jetstream.ConsumerInfo) error {
		_, _, err := consumers.client.SessionReadFloor(ctx, session)
		return err
	}},
}

// Every fresh call but Delete whose selection step finishes a delete an earlier call left open, a
// delete the server accepted, tells the hook SetDeleteFinished set of the session once, with the
// messages its consumer still owed, whatever it answers after: Info and UpdateFilter, which then find no current, each restart, which finds none
// either, KeepListed, which keeps nothing, each create, which makes a fresh current, CleanRetired,
// and the client's SessionReadFloor, whose handle the hook reaches through the client. The same
// call again finishes nothing and tells nothing. Delete answers that delete as its own and tells the
// hook nothing, so the listener decides it once, from its own answer.
func TestEveryFreshCallButDeleteTellsOfTheDeleteItsSelectionFinished(t *testing.T) {
	t.Parallel()
	const session = "ses_fresh_finished"
	filters := []string{contracts.LegacyAgentSubject(session)}
	for _, c := range finishingFreshCalls {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers, store := freshSessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			var told toldDeletes
			consumers.SetDeleteFinished(told.finished)
			name, info := openFreshDelete(t, consumers, store, session, filters)
			for range 2 {
				if _, err := owner.JS().Publish(filters[0], []byte("owed")); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Eventually(t, "the session's consumer to owe both messages", func() bool {
				held, err := owner.JS().ConsumerInfo(Stream, name)
				return err == nil && held.NumPending == 2
			})
			want := []toldDelete{{session: session, owed: 2}}
			call := func() error {
				return madeAgainOnceBack(ctx, func() error { return c.call(ctx, consumers, session, filters, info) })
			}
			err := call()
			if got := told.told(); !slices.Equal(got, want) {
				t.Fatalf("after %s, which answered %v, the hook was told of %v; want %v", c.name, err, got, want)
			}
			if _, err := owner.JS().ConsumerInfo(Stream, name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
				t.Fatalf("the consumer %s whose delete was left open: %v, want it deleted", name, err)
			}
			err = call()
			if got := told.told(); !slices.Equal(got, want) {
				t.Fatalf("after a second %s, which answered %v, the hook was told of %v; want %v", c.name, err, got, want)
			}
		})
	}
	t.Run("control: Delete answers it as its own", func(t *testing.T) {
		t.Parallel()
		_, consumers, store := freshSessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		var told toldDeletes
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
	t.Run("control: a delete that finds the consumer gone", func(t *testing.T) {
		t.Parallel()
		owner, consumers, store := freshSessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		var told toldDeletes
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
