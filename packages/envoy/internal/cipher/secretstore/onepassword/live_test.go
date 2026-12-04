//go:build onepasswordlive

package onepassword_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	sdk "github.com/1password/onepassword-sdk-go"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Five tests against a real 1Password vault, beside the registry's runs over the fake: the store
// contract over the SDK signed in with a service account token that may read and write the vault,
// the writer contract over the same, a retag that meets another writer's change
// (TestOnePasswordLiveARetagThatMeetsAnotherWritersChangeIsTagsChanged), the same race through op
// (TestOnePasswordLiveThroughOpAWriteKeepsOrReportsAnotherWritersChange), and the read-only
// control (TestOnePasswordLiveReadOnlyTokensCreateIsADenial), which signs in with a second service
// account's token that may only read it. Every item they make is titled under a random prefix of
// their own and archived at the end, so the vault's other items are untouched. They run only under
// the tag, with both tokens and op on PATH, and each name holds OnePassword, which c-op-live's run
// selects; a test whose token is unset skips, which a live run counts as failed:
//
//	BROKER_ONEPASSWORD_LIVE_VAULT=<vault id> OP_SERVICE_ACCOUNT_TOKEN=<read-write token> \
//	OP_SERVICE_ACCOUNT_TOKEN_READONLY=<read-only token> \
//	  go test -v -tags onepasswordlive ./internal/cipher/secretstore/onepassword/ -run OnePassword -count=1
//
// Never point them at the vault named Agent: it holds the website logins the agents use, and these
// tests create, change and archive items.
//
// Each live run spends requests from the account's daily limit, which every service account of
// the account shares, so a run reports what it spent (Fake counts nothing here; the live client
// does not count, so the spend is read with `op service-account ratelimit` before and after).

// liveVault is the vault the live tests write, or the test is skipped. The token is
// OP_SERVICE_ACCOUNT_TOKEN, which the tests read and hand to NewSDKClient, and which the writer's
// own sign-in reads as 1Password's tools do. Before any item operation it resolves the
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

// liveClient is the SDK client signed in with the service account token. When t ends it archives
// every active item the run made, which are the items titled with prefix (archiveUnder).
func liveClient(t *testing.T, vault, prefix string) onepassword.Client {
	t.Helper()
	client, err := onepassword.NewSDKClient(testwait.Context(t), os.Getenv("OP_SERVICE_ACCOUNT_TOKEN"), vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { archiveUnder(t, client, prefix) })
	return client
}

// TestOnePasswordLiveRunsTheStoreContract runs the store contract against the vault, on the rig
// the registry runs over the fake on every push (onepasswordtest.StoreRig); the live rig sleeps out
// the read lag the store documents, which the fake's clock skips.
func TestOnePasswordLiveRunsTheStoreContract(t *testing.T) {
	secretstoretest.StoreContract(t, "onepassword", func(t *testing.T) secretstoretest.StoreRig {
		vault, prefix := liveVault(t), livePrefix(t)
		return onepasswordtest.StoreRig(liveClient(t, vault, prefix), vault, prefix, time.Now,
			func(t *testing.T, d time.Duration) { t.Helper(); time.Sleep(d) })
	})
}

// TestOnePasswordLiveRunsTheWriterContract runs the writer contract against the vault, the writer
// signed in as the service account token says, as `agent-secrets secret` signs in there, on the
// rig the registry runs over the fake (onepasswordtest.Faults), so every case runs and none skips.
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
		return faults.WriterRig(w, prefix, liveClient(t, vault, prefix))
	})
}

// TestOnePasswordLiveReadOnlyTokensCreateIsADenial is c-op-live's read-only control, shown through the
// writer itself: signed in with a token the vault lets only read (OP_SERVICE_ACCOUNT_TOKEN_READONLY),
// a create's write is refused by 1Password, and the refusal is ErrDenied, a definite refusal after
// which nothing was written: not secretstore.ErrNotFound and not the request limit. The vault then
// holds no item of that title, as the read-write token lists it.
func TestOnePasswordLiveReadOnlyTokensCreateIsADenial(t *testing.T) {
	vault := liveVault(t)
	readOnly := os.Getenv("OP_SERVICE_ACCOUNT_TOKEN_READONLY")
	if readOnly == "" {
		t.Skip("OP_SERVICE_ACCOUNT_TOKEN_READONLY is not set")
	}
	prefix := livePrefix(t)
	ctx := testwait.Context(t)
	// The read-write client is made first, so its sweep of the prefix (liveClient) is registered
	// before any write: in the failure this control exists to catch, a read-only token that can
	// write, the item the create made is archived when the test ends, whichever check fails.
	readWrite := liveClient(t, vault, prefix)
	asReadOnly := onepassword.Options{
		SDKClient: func(ctx context.Context, _, vault string) (onepassword.Client, error) {
			return onepassword.NewSDKClient(ctx, readOnly, vault)
		},
	}
	w, err := onepassword.Backend{}.OpenWriter(ctx, secretstore.Settings{
		Store: onepassword.Name, Prefix: prefix,
		Fields: map[string]string{"onepassword_vault": vault},
		Words:  func(s string) string { return s },
	}, secretstore.WriterOptions{Stores: []secretstore.StoreOptions{asReadOnly}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	id := prefix + "denied-key"
	c := w.PrepareCreate(id, map[string]string{"owner": "ada@example.com", "tier": "agent"})
	if _, err := c.Begin(ctx); err != nil {
		t.Fatalf("Begin, a read the read-only token may make: %v", err)
	}
	err = c.Store(ctx, "denied-value")
	switch {
	case err == nil:
		t.Fatal("a create signed in with the read-only token was written; the vault's permissions must refuse it")
	case !errors.Is(err, onepassword.ErrDenied):
		t.Fatalf("the read-only create = %v; want onepassword.ErrDenied", err)
	case errors.Is(err, secretstore.ErrNotFound), errors.Is(err, onepassword.ErrRateLimited):
		t.Fatalf("the read-only create = %v; a denial is neither not-found nor the request limit", err)
	case !w.DefiniteRefusal(err):
		t.Fatalf("the read-only create = %v, which the writer does not read as a definite refusal", err)
	}
	t.Logf("the read-only create was refused: %v", err)
	overviews, err := readWrite.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range overviews {
		if o.Title == id {
			t.Errorf("the vault holds %s (%s) after a refused create", id, o.State)
		}
	}
}

// TestOnePasswordLiveARetagThatMeetsAnotherWritersChangeIsTagsChanged: against the vault, another
// writer changes the item between the retag's fresh read and its Put (onepasswordtest.Faults), so
// the Put names an older Version; 1Password refuses it, and the retag answers
// secretstore.ErrTagsChanged, a definite refusal, and the vault keeps the other writer's change.
func TestOnePasswordLiveARetagThatMeetsAnotherWritersChangeIsTagsChanged(t *testing.T) {
	vault := liveVault(t)
	prefix := livePrefix(t)
	ctx := testwait.Context(t)
	other := liveClient(t, vault, prefix)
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
	w, err := onepassword.Backend{}.OpenWriter(ctx, secretstore.Settings{
		Store: onepassword.Name, Prefix: prefix,
		Fields: map[string]string{"onepassword_vault": vault},
		Words:  func(s string) string { return s },
	}, secretstore.WriterOptions{Stores: []secretstore.StoreOptions{live}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	id := prefix + "stale-key"
	c := w.PrepareCreate(id, map[string]string{"owner": "ada@example.com", "tier": "agent"})
	if _, err := c.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Store(ctx, "v"); err != nil {
		t.Fatal(err)
	}
	held, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	fired := faults.ChangeBeforeNextPut(other, func(item *onepassword.Item) { item.Cipher["note"] = "the other writer's" })
	err = w.SetTags(ctx, id, held, map[string]string{"tier": "human"}, secretstore.TagCheck{})
	if !fired() {
		t.Fatal("the other writer's change was never made, so the retag met no stale write")
	}
	var unknown secretstore.TagsUnknown
	if !errors.Is(err, secretstore.ErrTagsChanged) || errors.As(err, &unknown) || !w.DefiniteRefusal(err) {
		t.Fatalf("a retag whose Put met another writer's change = %v; want secretstore.ErrTagsChanged, a definite refusal", err)
	}
	t.Logf("the retag that met another writer's change was refused: %v", err)
	now, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if now.Tags["note"] != "the other writer's" || now.Tags["tier"] != "agent" {
		t.Errorf("the item's tags are %v; want the other writer's change and the retag's tier unwritten", now.Tags)
	}
}

// TestOnePasswordLiveThroughOpAWriteKeepsOrReportsAnotherWritersChange forces the op client, op
// signed in with the service account token as op signs in, and has another writer, through the
// SDK, change the item between each write's read and the write (onepasswordtest.Faults). op takes
// a write naming an older version, so: a retag, written as field assignments of the cipher section
// alone, keeps the other writer's new value beside its own tier; and a value write, which sends the
// whole item, puts back the tag the other writer removed, and answers secretstore.TagsLanded
// saying that write may have been undone. op must be on PATH.
func TestOnePasswordLiveThroughOpAWriteKeepsOrReportsAnotherWritersChange(t *testing.T) {
	vault := liveVault(t)
	prefix := livePrefix(t)
	ctx := testwait.Context(t)
	other := liveClient(t, vault, prefix)
	faults := onepasswordtest.NewFaults(nil)
	throughOp := onepassword.Options{
		SDKClient: func(_ context.Context, _, vault string) (onepassword.Client, error) {
			faults.Client = onepassword.NewOpClient(vault, func(cmd *exec.Cmd) error { return cmd.Run() })
			return faults, nil
		},
	}
	w, err := onepassword.Backend{}.OpenWriter(ctx, secretstore.Settings{
		Store: onepassword.Name, Prefix: prefix,
		Fields: map[string]string{"onepassword_vault": vault},
		Words:  func(s string) string { return s },
	}, secretstore.WriterOptions{Stores: []secretstore.StoreOptions{throughOp}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	id := prefix + "op-key"
	c := w.PrepareCreate(id, map[string]string{"owner": "ada@example.com", "tier": "agent"})
	if _, err := c.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Store(ctx, "v"); err != nil {
		t.Fatalf("a create through op: %v", err)
	}
	read := func() onepassword.Item {
		t.Helper()
		overviews, err := other.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range overviews {
			if o.Title == id && o.State == onepassword.StateActive {
				items, err := other.Get(ctx, o.ID)
				if err != nil || len(items) != 1 {
					t.Fatalf("read %s: %v", id, err)
				}
				return items[0]
			}
		}
		t.Fatalf("the vault holds no active item titled %s", id)
		return onepassword.Item{}
	}

	held, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	fired := faults.ChangeBeforeNextPut(other, func(item *onepassword.Item) { item.Credential = "rotated" })
	if err := w.SetTags(ctx, id, held, map[string]string{"tier": "human"}, secretstore.TagCheck{}); err != nil {
		t.Fatalf("a retag through op: %v", err)
	}
	if !fired() {
		t.Fatal("the other writer's value was never set, so the retag met no other write")
	}
	if now := read(); now.Credential != "rotated" || now.Cipher["tier"] != "human" {
		t.Errorf("after the retag through op the value is %q and the tier %q; want the other writer's value, rotated, beside the retag's tier, human", now.Credential, now.Cipher["tier"])
	}

	fired = faults.ChangeBeforeNextPut(other, func(item *onepassword.Item) { delete(item.Cipher, "tier") })
	err = w.Set(ctx, id, "new")
	if !fired() {
		t.Fatal("the other writer's tag was never removed, so the value write met no other write")
	}
	if !secretstore.Landed(err) || !strings.Contains(err.Error(), "may have undone it") {
		t.Fatalf("a value write through op that met another writer's removal = %v; want secretstore.TagsLanded saying that write may have been undone", err)
	}
	t.Logf("the value write through op that met another write: %v", err)
	if now := read(); now.Credential != "new" {
		t.Errorf("after the value write through op the value is %q; want the new value, which stands", now.Credential)
	}
}

// archiveUnder archives every active item of the vault whose title holds prefix, a prefix of this
// run's own (livePrefix): the store rig's fixtures, an outside one ("x" before the prefix) among
// them, and every item the writer under test made, which the run cannot know by id.
func archiveUnder(t *testing.T, client onepassword.Client, prefix string) {
	t.Helper()
	overviews, err := client.List(context.Background())
	if err != nil {
		t.Errorf("list the vault to archive this run's items: %v (archive the items titled %s* by hand)", err, prefix)
		return
	}
	for _, o := range overviews {
		if o.State == onepassword.StateActive && strings.Contains(o.Title, prefix) {
			if err := client.Archive(context.Background(), o.ID); err != nil {
				t.Errorf("archive %s: %v (archive it by hand in the 1Password app)", o.Title, err)
			}
		}
	}
}
