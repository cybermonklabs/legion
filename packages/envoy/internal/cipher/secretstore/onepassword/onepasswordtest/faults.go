package onepasswordtest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
)

// ErrAnswerLost is the error of a call whose answer LoseNextAnswer lost: the call was carried out,
// and its caller cannot tell.
var ErrAnswerLost = errors.New("the connection to 1Password closed before its answer came")

// Faults is Client with the faults a test arms between it and its caller, each for the next call
// of its kind (CallList and the others): a loss lets the call reach Client and throws its answer
// away, and a denial refuses the call before it reaches Client. A writer cannot tell either from
// the service's own. Every 1Password rig arms its faults here, the fake's over Fake and the live
// run's over the SDK client against a real vault, which cannot be asked to lose or refuse one
// call; this file imports no SDK, so the faults the live run arms are the ones every run proves
// over the fake.
type Faults struct {
	onepassword.Client

	mu   sync.Mutex
	lose map[string]*atomic.Bool
	deny map[string]string
}

// NewFaults is client with no fault armed. A rig whose client is made later, by the writer's own
// sign-in, sets Client before the writer's first call.
func NewFaults(client onepassword.Client) *Faults {
	return &Faults{Client: client, lose: map[string]*atomic.Bool{}, deny: map[string]string{}}
}

// LoseNextAnswer makes the next call of kind call that Client carries out answer ErrAnswerLost in
// place of Client's answer, and answers fired, which reports whether that call came and its answer
// was lost (secretstoretest.WriterRig.LoseNextAnswer): a case that arms a loss reads it before it
// judges the outcome, so a loss that never fired fails the case rather than passing it. A call
// Client fails keeps its own error, and the loss stays armed for the next.
func (f *Faults) LoseNextAnswer(call string) (fired func() bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	done := &atomic.Bool{}
	f.lose[call] = done
	return done.Load
}

// DenyNext makes the next call of kind call answer an error wrapping onepassword.ErrDenied, with
// message as 1Password's own words, before it reaches Client.
func (f *Faults) DenyNext(call, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deny[call] = message
}

// contractCalls are the client calls each writer contract call makes (secretstoretest.WriterRig):
// restore makes none, since 1Password has no call that restores an archived item.
var contractCalls = map[string]string{
	"create": CallCreate, "set": CallPut, "tags": CallPut, "delete": CallArchive,
}

// WriterRig is the writer contract's rig over w, a 1Password writer whose client is f: the
// contract's losses and denials are f's, on the client call each contract call makes
// (contractCalls), and another writer's tag write goes through other, a client of the same vault
// that f stands outside of, so it spends none of f's faults. A contract call that makes no client
// call, restore, arms nothing, and its loss never fires.
func (f *Faults) WriterRig(w secretstore.Writer, prefix string, other onepassword.Client) secretstoretest.WriterRig {
	return secretstoretest.WriterRig{
		Writer: w, Prefix: prefix,
		LoseNextAnswer: func(call string) func() bool {
			c, named := contractCalls[call]
			if !named {
				return func() bool { return false }
			}
			return f.LoseNextAnswer(c)
		},
		DenyNext: func(call, message string) {
			if c, named := contractCalls[call]; named {
				f.DenyNext(c, message)
			}
		},
		Retag: func(t *testing.T, id string, tags map[string]string) {
			t.Helper()
			retag(t, other, id, tags)
		},
	}
}

// StoreRig is the store contract's rig over client, a client of vault: each fixture is an API
// Credential item it makes under prefix through client, its value the credential and its tags the
// cipher section's fields, archived for one scheduled for deletion, and keep is told each item it
// makes. A fixture written again is read first and its new title, value and tags written onto what
// was read (onepassword.ErrUnreadPut). The registry runs it over the fake on every push, with a
// fake clock; the live run gives it the SDK client and the wall clock, so the rig a real vault
// meets is the one every push proves.
func StoreRig(client onepassword.Client, vault, prefix string, now func() time.Time, pass func(t *testing.T, d time.Duration), keep func(id string)) secretstoretest.StoreRig {
	ids := map[string]string{}
	return secretstoretest.StoreRig{
		Store: onepassword.New(client, vault, onepassword.Unlimited, now), Prefix: prefix,
		ReadLag: onepassword.ReadLag, Pass: pass,
		Put: func(t *testing.T, f secretstoretest.Fixture) {
			t.Helper()
			ctx := context.Background()
			title := prefix + f.Slug
			if f.Outside {
				title = "x" + title
			}
			held, err := putFixture(ctx, client, ids[f.Slug], title, f.Value, f.Tags)
			if err != nil {
				t.Fatalf("put %s: %v", title, err)
			}
			ids[f.Slug] = held.ID
			keep(held.ID)
			if f.Deleted {
				if err := client.Archive(ctx, held.ID); err != nil {
					t.Fatalf("archive %s: %v", title, err)
				}
			}
		},
		Remove: func(t *testing.T, slug string) {
			t.Helper()
			if err := client.Archive(context.Background(), ids[slug]); err != nil {
				t.Fatalf("archive %s: %v", slug, err)
			}
		},
	}
}

// putFixture makes an item titled title where id names none, and otherwise reads the item of id
// and writes title, value and tags onto what it read.
func putFixture(ctx context.Context, client onepassword.Client, id, title, value string, tags map[string]string) (onepassword.Item, error) {
	if id == "" {
		return client.Create(ctx, onepassword.Item{Title: title, Credential: value, Cipher: maps.Clone(tags)})
	}
	read, err := client.Get(ctx, id)
	if err != nil {
		return onepassword.Item{}, err
	}
	if len(read) != 1 {
		return onepassword.Item{}, fmt.Errorf("read %s: %d items", id, len(read))
	}
	item := read[0]
	item.Title, item.Credential, item.Cipher = title, value, maps.Clone(tags)
	return client.Put(ctx, item)
}

// retag is another writer's tag write: it reads the active item titled id through client, merges
// tags into its cipher section and writes it back, keeping the fields it did not set.
func retag(t *testing.T, client onepassword.Client, id string, tags map[string]string) {
	t.Helper()
	ctx := context.Background()
	overviews, err := client.List(ctx)
	if err != nil {
		t.Fatalf("another writer's retag of %s: %v", id, err)
	}
	for _, o := range overviews {
		if o.Title != id || o.State != onepassword.StateActive {
			continue
		}
		full, err := client.Get(ctx, o.ID)
		if err != nil || len(full) != 1 {
			t.Fatalf("another writer's retag of %s: read %d items, %v", id, len(full), err)
		}
		item := full[0]
		if item.Cipher == nil {
			item.Cipher = map[string]string{}
		}
		maps.Copy(item.Cipher, tags)
		if _, err := client.Put(ctx, item); err != nil {
			t.Fatalf("another writer's retag of %s: %v", id, err)
		}
		return
	}
	t.Fatalf("another writer's retag: the vault holds no active item titled %s", id)
}

// before answers the denial armed for call, which it disarms, and nil where none is.
func (f *Faults) before(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	message, denied := f.deny[call]
	if !denied {
		return nil
	}
	delete(f.deny, call)
	return fmt.Errorf("%w: %s", onepassword.ErrDenied, message)
}

// lost reports whether a loss is armed for call, which it disarms and marks fired, once Client has
// carried the call out; a call Client failed leaves the loss armed.
func (f *Faults) lost(call string, err error) bool {
	if err != nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fired, armed := f.lose[call]
	if !armed {
		return false
	}
	delete(f.lose, call)
	fired.Store(true)
	return true
}

func (f *Faults) Create(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	if err := f.before(CallCreate); err != nil {
		return onepassword.Item{}, err
	}
	made, err := f.Client.Create(ctx, item)
	if f.lost(CallCreate, err) {
		return onepassword.Item{}, ErrAnswerLost
	}
	return made, err
}

func (f *Faults) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	if err := f.before(CallPut); err != nil {
		return onepassword.Item{}, err
	}
	put, err := f.Client.Put(ctx, item)
	if f.lost(CallPut, err) {
		return onepassword.Item{}, ErrAnswerLost
	}
	return put, err
}

func (f *Faults) Archive(ctx context.Context, id string) error {
	if err := f.before(CallArchive); err != nil {
		return err
	}
	err := f.Client.Archive(ctx, id)
	if f.lost(CallArchive, err) {
		return ErrAnswerLost
	}
	return err
}
