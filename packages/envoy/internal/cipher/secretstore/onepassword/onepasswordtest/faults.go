package onepasswordtest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/secretstoretest"
)

var ErrAnswerLost = errors.New("the connection to 1Password closed before its answer came")

type Faults struct {
	onepassword.Client

	mu     sync.Mutex
	lose   map[string]*atomic.Bool
	deny   map[string]string
	change func(ctx context.Context, id string)
}

func NewFaults(client onepassword.Client) *Faults {
	return &Faults{Client: client, lose: map[string]*atomic.Bool{}, deny: map[string]string{}}
}

func (f *Faults) LoseNextAnswer(call string) (fired func() bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	done := &atomic.Bool{}
	f.lose[call] = done
	return done.Load
}

func (f *Faults) DenyNext(call, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deny[call] = message
}

func (f *Faults) changeNow(ctx context.Context, id string) {
	f.mu.Lock()
	change := f.change
	f.change = nil
	f.mu.Unlock()
	if change != nil {
		change(ctx, id)
	}
}

func (f *Faults) ChangeBeforeNextPut(other onepassword.Client, edit func(*onepassword.Item)) (fired func() bool) {
	done := &atomic.Bool{}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.change = func(ctx context.Context, id string) {
		read, err := other.Get(ctx, id)
		if err != nil || len(read) != 1 {
			return
		}
		item := read[0]
		edit(&item)
		if _, err := other.Put(ctx, item); err == nil {
			done.Store(true)
		}
	}
	return done.Load
}

var contractCalls = map[string]string{
	"create": CallCreate, "set": CallPut, "tags": CallPut, "delete": CallArchive,
}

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
	f.changeNow(ctx, item.ID)
	put, err := f.Client.Put(ctx, item)
	if f.lost(CallPut, err) {
		return onepassword.Item{}, ErrAnswerLost
	}
	return put, err
}

func (f *Faults) PutTags(ctx context.Context, item onepassword.Item, set map[string]string, removed []string) (onepassword.Item, error) {
	if err := f.before(CallPut); err != nil {
		return onepassword.Item{}, err
	}
	f.changeNow(ctx, item.ID)
	put, err := f.Client.PutTags(ctx, item, set, removed)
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
