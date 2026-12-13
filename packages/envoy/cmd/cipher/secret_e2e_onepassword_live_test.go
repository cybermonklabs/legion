//go:build onepasswordlive

package main

import (
	"context"
	"os"
	"strings"
	"testing"

	sdk "github.com/1password/onepassword-sdk-go"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// onePasswordE2ELive is true in this build: the onepassword e2e store is the test vault.
const onePasswordE2ELive = true

// onePasswordLiveSettings are what the onepassword e2e store needs on the test vault: the broker's
// own settings, which it opens the store with as cipherd does (BROKER_ONEPASSWORD_TOKEN_FILE names
// the read-only token's file); the read-write token the CLI's 1Password writer signs in with
// (OP_SERVICE_ACCOUNT_TOKEN, read as 1Password's own tools read it); and the rig's database.
var onePasswordLiveSettings = []string{
	"BROKER_ONEPASSWORD_VAULT", "BROKER_ONEPASSWORD_TOKEN_FILE", "BROKER_ONEPASSWORD_DAILY_REQUESTS",
	"OP_SERVICE_ACCOUNT_TOKEN", "BROKER_TEST_DATABASE_URL",
}

// onePasswordE2ERig is an e2e rig on the test vault. A missing setting (onePasswordLiveSettings)
// fails t, naming each: a live run whose tests skipped would count as failed, so none skips, and
// the rig's database is among them, since the rig would skip without it. The broker then opens the
// store as cipherd does (ciphertest.WithOpenedSecretStore), reading with the read-only token under
// a title prefix of this run's own (onepasswordtest.LivePrefix), so a setting its ParseConfig or
// OpenStore refuses fails t before any call to 1Password. The vault named Agent is refused next, by
// name or by ID (onepasswordtest.GuardLiveVault, the rig's store check), before the rig's first
// read of the vault: the guard's lookup reads the vault list, and every call after it can write.
// The rig's two fixtures are made in the vault through the read-write token, and every active item
// under the prefix is archived when t ends (onepasswordtest.ArchiveUnder). The CLI's writer opens
// with 1Password's own sign-in, through the SDK with the read-write token.
func onePasswordE2ERig(t *testing.T, options ...ciphertest.Option) (*ciphertest.Rig, e2eStore, *testStores) {
	t.Helper()
	var missing []string
	for _, name := range onePasswordLiveSettings {
		if os.Getenv(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("the onepassword e2e store is the test vault under -tags onepasswordlive, and these settings are unset: %s; a live run fails rather than skip", strings.Join(missing, ", "))
	}
	ctx := testwait.Context(t)
	vault, readWrite := os.Getenv("BROKER_ONEPASSWORD_VAULT"), os.Getenv("OP_SERVICE_ACCOUNT_TOKEN")
	prefix := onepasswordtest.LivePrefix(t)
	// The registry's entry, as cipherd mounts it: the lookup is the test's, so ciphertest links no
	// store of its own.
	backend, err := backends.Lookup(onepassword.Name)
	if err != nil {
		t.Fatal(err)
	}
	// The guard runs once the store is open, so the settings the broker refuses refuse first, and
	// before the rig's first read of the vault, since its lookup reads the vault list and every call
	// after it can write.
	guard := func(ctx context.Context) error {
		return onepasswordtest.GuardLiveVault(ctx, vault, onepasswordtest.VaultTitle(readWrite))
	}
	rig := ciphertest.NewRig(t, append(options, ciphertest.WithSecretsPrefix(prefix), ciphertest.WithOpenedSecretStore(backend), ciphertest.WithStoreCheck(guard))...)
	writer, err := onepassword.NewSDKClient(ctx, readWrite, vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { onepasswordtest.ArchiveUnder(t, writer, prefix) })
	// raw is the SDK itself, signed in with the read-write token, for what the store's own code
	// must not answer: an item deleted for good, which no onepassword.Client call does (Archive
	// leaves it in the vault's Archive, where the store still lists it), and the stored value,
	// read from the item's credential field.
	raw, err := sdk.NewClient(ctx, sdk.WithServiceAccountToken(readWrite), sdk.WithIntegrationInfo("cipher live test", "1"))
	if err != nil {
		t.Fatalf("sign in to the SDK with the read-write token: %v", err)
	}
	put := func(s memory.Secret) {
		if _, err := writer.Create(ctx, onePasswordE2EItem(prefix, s)); err != nil {
			t.Fatalf("make %s in the test vault: %v", s.Name, err)
		}
	}
	for _, s := range e2eFixtures() {
		put(s)
	}
	stores := newTestStores(t)
	stores.onepassword = onepassword.Options{}
	// titled is every item of the vault whose title is the one a session asks for as name.
	titled := func(name string) []onepassword.Overview {
		overviews, err := writer.List(ctx)
		if err != nil {
			t.Fatalf("list the test vault: %v", err)
		}
		var items []onepassword.Overview
		for _, o := range overviews {
			if o.Title == onePasswordE2ETitle(t, prefix, name) {
				items = append(items, o)
			}
		}
		return items
	}
	return rig, e2eStore{
		put: put,
		remove: func(name string) {
			for _, o := range titled(name) {
				if err := raw.Items().Delete(ctx, vault, o.ID); err != nil {
					t.Fatalf("delete %s from the test vault: %v", o.Title, err)
				}
			}
		},
		listed: func(name string) bool { return len(titled(name)) > 0 },
		value: func(name string) string {
			for _, o := range titled(name) {
				if o.State != onepassword.StateActive {
					continue
				}
				item, err := raw.Items().Get(ctx, vault, o.ID)
				if err != nil {
					t.Fatalf("read %s from the test vault: %v", o.Title, err)
				}
				for _, f := range item.Fields {
					if f.ID == "credential" && (f.SectionID == nil || *f.SectionID == "") {
						return f.Value
					}
				}
				t.Fatalf("the test vault's item %s holds no credential field", o.Title)
			}
			t.Fatalf("the test vault holds no active item of %s", name)
			return ""
		},
		restores: false,
	}, stores
}
