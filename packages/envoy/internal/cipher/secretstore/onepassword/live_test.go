//go:build onepasswordlive

package onepassword_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two contracts against a real 1Password vault, which R4 of dispatch://INFRA-3928 asks for
// beside the fake: the store contract over the SDK signed in with a service account token, and the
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
		w, err := onepassword.Backend{}.OpenWriter(testwait.Context(t), secretstore.Settings{
			Store: onepassword.Name, Prefix: prefix,
			Fields: map[string]string{"onepassword_vault": vault},
			Words:  func(s string) string { return s },
		}, secretstore.WriterOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		other, keep := liveClient(t, vault)
		return secretstoretest.WriterRig{
			Writer: w, Prefix: prefix,
			// A live vault loses no answer and denies no call on request: the cases that arm one
			// read fired and skip themselves where it never fires.
			LoseNextAnswer: func(string) func() bool { return func() bool { return false } },
			DenyNext:       func(string, string) {},
			Retag: func(t *testing.T, id string, tags map[string]string) {
				t.Helper()
				items, err := other.List(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				for _, o := range items {
					if o.Title != id || o.State != onepassword.StateActive {
						continue
					}
					full, err := other.Get(context.Background(), o.ID)
					if err != nil || len(full) != 1 {
						t.Fatalf("read %s: %v", id, err)
					}
					item := full[0]
					if item.Cipher == nil {
						item.Cipher = map[string]string{}
					}
					maps.Copy(item.Cipher, tags)
					if _, err := other.Put(context.Background(), item); err != nil {
						t.Fatalf("another writer's retag of %s: %v", id, err)
					}
					keep(item.ID)
					return
				}
				t.Fatalf("another writer's retag: the vault holds no active item titled %s", id)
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
