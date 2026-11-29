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
	"testing"
	"time"

	sdk "github.com/1password/onepassword-sdk-go"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two contracts against a real 1Password vault, beside the registry's runs over the fake: the
// store contract over the SDK signed in with a service account token, and the writer contract
// over the same. Every item they make is titled under a random prefix of their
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
// OP_SERVICE_ACCOUNT_TOKEN, which NewSDKClient reads. Before any item operation it resolves the
// vault's ID to its title through the SDK's read-only vault list and refuses the protected vault,
// by name or by ID, and a vault it cannot identify (guardLiveVault).
func liveVault(t *testing.T) string {
	t.Helper()
	vault := os.Getenv("BROKER_ONEPASSWORD_LIVE_VAULT")
	if vault == "" {
		t.Skip("BROKER_ONEPASSWORD_LIVE_VAULT is not set")
	}
	token := os.Getenv("OP_SERVICE_ACCOUNT_TOKEN")
	if token == "" {
		t.Skip("OP_SERVICE_ACCOUNT_TOKEN is not set")
	}
	if err := guardLiveVault(testwait.Context(t), vault, sdkVaultTitle(token)); err != nil {
		t.Fatal(err)
	}
	return vault
}

// sdkVaultTitle resolves a vault ID to its title with the SDK, signed in with token: it lists the
// vaults the token can see, a read-only call that touches no item, and answers the title of the
// one whose ID is id, or an error where the token sees none.
func sdkVaultTitle(token string) func(ctx context.Context, id string) (string, error) {
	return func(ctx context.Context, id string) (string, error) {
		client, err := sdk.NewClient(ctx, sdk.WithServiceAccountToken(token), sdk.WithIntegrationInfo("cipher live test", "1"))
		if err != nil {
			return "", fmt.Errorf("sign in to list the vaults: %w", err)
		}
		vaults, err := client.Vaults().List(ctx)
		if err != nil {
			return "", fmt.Errorf("list the vaults: %w", err)
		}
		for _, v := range vaults {
			if v.ID == id {
				return v.Title, nil
			}
		}
		return "", fmt.Errorf("the token sees no vault with id %q", id)
	}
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
// signed in as the service account token says, as `agent-secrets secret` signs in there. Its rig
// is the one the registry runs over the fake on every run (onepasswordtest.Faults.WriterRig), with
// the faults in front of the SDK client: a loss is the real call, made against the vault, with its
// answer thrown away, as a connection that drops after 1Password acted; and a denial is refused at
// the client's edge before the call, since a real vault cannot be asked to refuse one call of a
// token that may write, and the writer cannot tell that refusal from the service's. So every
// case runs and none skips. The contract's restore case meets secretstore.ErrNoRestore: 1Password
// has no call that restores an archived item, and the item stays in the vault's Archive for a
// person to deal with.
func TestOnePasswordLiveRunsTheWriterContract(t *testing.T) {
	secretstoretest.WriterContract(t, "onepassword", func(t *testing.T) secretstoretest.WriterRig {
		vault := liveVault(t)
		prefix := livePrefix(t)
		// The writer's own sign-in makes its client, so the faults take it as it is made.
		faults := onepasswordtest.NewFaults(nil)
		live := onepassword.Options{
			SDKClient: func(ctx context.Context, token, vault string) (onepassword.Client, error) {
				client, err := onepassword.NewSDKClient(ctx, token, vault)
				if err != nil {
					return nil, err
				}
				faults.Client = client
				return faults, nil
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
		return faults.WriterRig(w, prefix, other)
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
