package lists

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

// Names are the sessions that one session has replaced, as one reading or write has them.
type Names struct {
	mailrules.Names
	stored stores.Replaced
	at     stores.Record
}

// WrittenAt is when the server stored the value that Keeper.Names has read.
func (n Names) WrittenAt() time.Time { return n.at.Value.StoredAt }

// Names reads the sessions that session has replaced.
func (k *Keeper) Names(ctx context.Context, store *stores.Store, session string) (Names, error) {
	at, held, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return Names{}, k.failed(session, "the names of the replaced sessions were not read", err)
	}
	return Names{Names: forms.Names(held), stored: held, at: at}, nil
}

// PutNames writes next over held, the names of session, and returns them as they stand then. ErrChanged says that
// another writer was first.
func (k *Keeper) PutNames(ctx context.Context, store *stores.Store, session string, held Names, next mailrules.Names) (Names, error) {
	stored := forms.StoredNames(held.stored, next)
	body, err := stores.EncodeReplaced(stored)
	if err != nil {
		return held, k.failed(session, "the names of the replaced sessions were not written", err)
	}
	at, err := k.put(ctx, &call{store: store}, session, held.at, body)
	if err != nil {
		return held, err
	}
	return Names{Names: next, stored: stored, at: at}, nil
}

// NoteLed notes by mailrules.NoteLed in held, the names of session, that the handovers of led lead to it. It returns the
// names as they stand then, and the sessions of led that have to stay in unfinished.
func (k *Keeper) NoteLed(ctx context.Context, store *stores.Store, session string, held Names, led []string) (next Names, waits []string, err error) {
	after, waits, changed := mailrules.NoteLed(session, held.Names, led, k.settings.Clock.Now().UnixMilli())
	if !changed {
		return held, waits, nil
	}
	next, err = k.PutNames(ctx, store, session, held, after)
	return next, waits, err
}
