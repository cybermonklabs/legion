//go:build onepasswordlive

package onepassword_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two contracts against a real 1Password vault, which this store's approved requirements ask
// for beside the fake: the store contract over the SDK signed in with a service account token, and the
// writer contract over the same. Every item they make is titled under a random prefix of their
// own and archived at the end, so the vault's other items are untouched. They run only under the
// tag:
//
//	BROKER_ONEPASSWORD_LIVE_VAULT=<vault id> OP_SERVICE_ACCOUNT_TOKEN=<token> \
//	  go test -tags onepasswordlive ./internal/cipher/secretstore/onepassword/ -run Live -count=1 -v
//
// Never point them at the vault named Agent: it holds the website logins the agents use, and these
// tests create, change and archive items.
//
// Each live run spends requests from the account's daily limit, which every service account of
// the account shares, so a run reports what it spent (Fake counts nothing here; the live client
// does not count, so the spend is read with `op service-account ratelimit` before and after).

// liveVault is the vault the live tests write, or the test is skipped. The token is the SDK's own
// OP_SERVICE_ACCOUNT_TOKEN, which NewSDKClient reads.
func liveVault(t *testing.T) string {
	t.Helper()
	vault := os.Getenv("BROKER_ONEPASSWORD_LIVE_VAULT")
	if vault == "" {
		t.Skip("BROKER_ONEPASSWORD_LIVE_VAULT is not set")
	}
	if os.Getenv("OP_SERVICE_ACCOUNT_TOKEN") == "" {
		t.Skip("OP_SERVICE_ACCOUNT_TOKEN is not set")
	}
	if vault == "Agent" {
		t.Fatal("BROKER_ONEPASSWORD_LIVE_VAULT names the vault Agent, which holds the agents' website logins; make a vault of its own for these tests")
	}
	return vault
}

// livePrefix is a title prefix of this run's own, so two runs never meet.
func livePrefix(t *testing.T) string {
	t.Helper()
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	return "cipher-live-" + hex.EncodeToString(nonce[:]) + "-"
}

// liveClient is the SDK client signed in with the service account token, and the items it made,
// which are archived when t ends.
func liveClient(t *testing.T, vault string) (onepassword.Client, func(id string)) {
	t.Helper()
	ctx := testwait.Context(t)
	client, err := onepassword.NewSDKClient(ctx, os.Getenv("OP_SERVICE_ACCOUNT_TOKEN"), vault)
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]bool{}
	t.Cleanup(func() {
		for id := range made {
			if err := client.Archive(context.Background(), id); err != nil && !errors.Is(err, secretstore.ErrNotFound) {
				t.Errorf("archive %s: %v (archive it by hand in the 1Password app)", id, err)
			}
		}
	})
	return client, func(id string) { made[id] = true }
}

// TestOnePasswordLiveRunsTheStoreContract runs the store contract against the vault: each fixture
// is an API Credential item this run makes, its value the credential and its tags the cipher
// section's fields, an archived item for one scheduled for deletion.
func TestOnePasswordLiveRunsTheStoreContract(t *testing.T) {
	secretstoretest.StoreContract(t, "onepassword", func(t *testing.T) secretstoretest.StoreRig {
		vault := liveVault(t)
		client, keep := liveClient(t, vault)
		prefix := livePrefix(t)
		ids := map[string]string{}
		return secretstoretest.StoreRig{
			Store:   onepassword.New(client, vault, onepassword.Unlimited, time.Now),
			Prefix:  prefix,
			ReadLag: onepassword.ReadLag,
			// A live rig sleeps out the lag the store documents, which the fake's clock skips.
			Pass: func(t *testing.T, d time.Duration) { t.Helper(); time.Sleep(d) },
			Put: func(t *testing.T, f secretstoretest.Fixture) {
				t.Helper()
				title := prefix + f.Slug
				if f.Outside {
					title = "x" + title
				}
				item := onepassword.Item{ID: ids[f.Slug], Title: title, State: onepassword.StateActive, Credential: f.Value, Cipher: maps.Clone(f.Tags)}
				held, err := put(t, client, item)
				if err != nil {
					t.Fatalf("put %s: %v", title, err)
				}
				ids[f.Slug] = held.ID
				keep(held.ID)
				if f.Deleted {
					if err := client.Archive(context.Background(), held.ID); err != nil {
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
	})
}

// TestOnePasswordLiveRunsTheWriterContract runs the writer contract against the vault, the writer
// signed in as the service account token says, as `agent-secrets secret` signs in there. The
// contract's restore case meets secretstore.ErrNoRestore: 1Password has no call that restores an
// archived item, and the item stays in the vault's Archive for a person to deal with.
func TestOnePasswordLiveRunsTheWriterContract(t *testing.T) {
	secretstoretest.WriterContract(t, "onepassword", func(t *testing.T) secretstoretest.WriterRig {
		vault := liveVault(t)
		prefix := livePrefix(t)
		arms := &liveArms{arms: map[string]liveArm{}}
		live := onepassword.Options{
			SDKClient: func(ctx context.Context, token, vault string) (onepassword.Client, error) {
				client, err := onepassword.NewSDKClient(ctx, token, vault)
				if err != nil {
					return nil, err
				}
				return armed{Client: client, arms: arms}, nil
			},
		}
		w, err := onepassword.Backend{}.OpenWriter(testwait.Context(t), secretstore.Settings{
			Store: onepassword.Name, Prefix: prefix,
			Fields: map[string]string{"onepassword_vault": vault},
			Words:  func(s string) string { return s },
		}, secretstore.WriterOptions{Stores: []secretstore.StoreOptions{live}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		other, _ := liveClient(t, vault)
		return secretstoretest.WriterRig{
			Writer: w, Prefix: prefix,
			// A loss is the real call, made against the vault, with its answer thrown away, as a
			// connection that drops after 1Password acted: arms.lose does it between the writer
			// and the client (liveArms).
			LoseNextAnswer: liveLoseNextAnswer(arms),
			DenyNext:       liveDenyNext(t),
			Retag: func(t *testing.T, id string, tags map[string]string) {
				t.Helper()
				liveRetag(t, other, id, tags)
			},
		}
	})
}

// put makes the item where it has no id, and writes it where it has one.
func put(t *testing.T, client onepassword.Client, item onepassword.Item) (onepassword.Item, error) {
	t.Helper()
	if item.ID == "" {
		return client.Create(context.Background(), item)
	}
	return client.Put(context.Background(), item)
}

// liveCalls names the client call each contract call makes, so a loss is armed on the one the
// writer is about to make.
var liveCalls = map[string]string{
	"create": "Create", "set": "Put", "tags": "Put", "delete": "Archive", "restore": "Archive",
}

// liveArm is one armed fault: lose throws the call's answer away once it has been made, and fired
// records that it happened, which the contract's cases read.
type liveArm struct {
	lose  bool
	fired *atomic.Bool
}

// liveArms are the faults armed on the live client, one per call name.
type liveArms struct {
	mu   sync.Mutex
	arms map[string]liveArm
}

func (a *liveArms) set(call string, arm liveArm) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.arms[call] = arm
}

// take answers the fault armed for call, and disarms it, so each arming fires once.
func (a *liveArms) take(call string) (liveArm, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	arm, armed := a.arms[call]
	delete(a.arms, call)
	return arm, armed
}

// armed is the live client with the rig's faults between it and the writer: a call reaches
// 1Password as it would, and only its answer is thrown away.
type armed struct {
	onepassword.Client
	arms *liveArms
}

// after makes the call's answer the loss the rig armed, once the call itself has been made.
func (a armed) after(call string, err error) error {
	arm, armed := a.arms.take(call)
	if !armed || !arm.lose || err != nil {
		return err
	}
	arm.fired.Store(true)
	return errAnswerLost
}

func (a armed) Create(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	made, err := a.Client.Create(ctx, item)
	return made, a.after("Create", err)
}

func (a armed) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	put, err := a.Client.Put(ctx, item)
	return put, a.after("Put", err)
}

func (a armed) Archive(ctx context.Context, id string) error {
	return a.after("Archive", a.Client.Archive(ctx, id))
}

// errAnswerLost is the answer a lost call gives the writer: the connection closed after
// 1Password acted, so the writer cannot tell whether it did. It matches what the fake's loss
// gives (onepasswordtest.ErrAnswerLost), which is the same situation off the wire.
var errAnswerLost = errors.New("the connection to 1Password closed before its answer came")

// liveLoseNextAnswer is the rig's loss: the next call of its kind reaches 1Password and its
// answer is thrown away (armed), and fired reports that it happened.
func liveLoseNextAnswer(arms *liveArms) func(call string) func() bool {
	return func(call string) func() bool {
		fired := &atomic.Bool{}
		arms.set(liveCalls[call], liveArm{lose: true, fired: fired})
		return fired.Load
	}
}

// liveDenyNext is the one hook a real vault cannot be asked for: the token this rig signs in with
// may write, and 1Password offers no way to make one call refuse. The read-only token's denial is
// its own live case, so the contract's denial case is skipped by name, with its reason, rather
// than passed.
func liveDenyNext(t interface{ Skipf(string, ...any) }) func(call, message string) {
	return func(call, message string) {
		t.Skipf("a live 1Password vault cannot be made to deny one %s call: the rig's token may write, and the service offers no per-call refusal. The read-only token's denial is checked by the live permission case instead.", call)
	}
}

// sprintf is fmt.Sprintf, named here so the adapter test can record a skip's words.
func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// liveRetag is another writer's tag write against the vault: it reads the active item of that
// title through client, merges tags into its cipher section and writes it back, keeping the
// fields the writer under test did not set.
func liveRetag(t *testing.T, client onepassword.Client, id string, tags map[string]string) {
	t.Helper()
	items, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range items {
		if o.Title != id || o.State != onepassword.StateActive {
			continue
		}
		full, err := client.Get(context.Background(), o.ID)
		if err != nil || len(full) != 1 {
			t.Fatalf("read %s: %v", id, err)
		}
		item := full[0]
		if item.Cipher == nil {
			item.Cipher = map[string]string{}
		}
		maps.Copy(item.Cipher, tags)
		if _, err := client.Put(context.Background(), item); err != nil {
			t.Fatalf("another writer's retag of %s: %v", id, err)
		}
		return
	}
	t.Fatalf("another writer's retag: the vault holds no active item titled %s", id)
}
