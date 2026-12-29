//go:build onepasswordlive

package main

import (
	"context"
	"os"
	"strings"
	"testing"

	sdk "github.com/1password/onepassword-sdk-go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/backends"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const onePasswordE2ELive = true

var onePasswordLiveSettings = []string{
	"BROKER_ONEPASSWORD_VAULT", "BROKER_ONEPASSWORD_TOKEN_FILE", "BROKER_ONEPASSWORD_DAILY_REQUESTS",
	"OP_SERVICE_ACCOUNT_TOKEN", "BROKER_TEST_DATABASE_URL",
}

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
	backend, err := backends.Lookup(onepassword.Name)
	if err != nil {
		t.Fatal(err)
	}
	guard := func(ctx context.Context) error {
		return onepasswordtest.GuardLiveVault(ctx, vault, onepasswordtest.VaultTitle(readWrite))
	}
	rig := ciphertest.NewRig(t, append(options, ciphertest.WithSecretsPrefix(prefix), ciphertest.WithOpenedSecretStore(backend), ciphertest.WithStoreCheck(guard))...)
	writer, err := onepassword.NewSDKClient(ctx, readWrite, vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { onepasswordtest.ArchiveUnder(t, writer, prefix) })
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
