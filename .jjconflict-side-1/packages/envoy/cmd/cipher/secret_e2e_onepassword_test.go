//go:build !onepasswordlive

package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
)

// onePasswordE2ELive is false in this build: the onepassword e2e store is one onepasswordtest.Fake
// in this process. Under -tags onepasswordlive it is the test vault
// (secret_e2e_onepassword_live_test.go).
const onePasswordE2ELive = false

// onePasswordE2ERig is an e2e rig whose broker reads the 1Password store over one
// onepasswordtest.Fake, which holds the rig's two fixtures under testOnePasswordPrefix, a title
// prefix the store takes (WithSecretsPrefix), with the store's own reread budget, as the live run's
// broker has it, and the CLI's 1Password writer signed in through op as rigOperator to the same
// fake.
func onePasswordE2ERig(t *testing.T, options ...ciphertest.Option) (*ciphertest.Rig, e2eStore, *testStores) {
	t.Helper()
	fake := &onepasswordtest.Fake{}
	put := func(s memory.Secret) { fake.Hold(onePasswordE2EItem(testOnePasswordPrefix, s)) }
	for _, s := range e2eFixtures() {
		put(s)
	}
	fields := settingsfields.Of(onepassword.SettingsFields{Vault: testOnePasswordVault})
	store := onepassword.New(fake, testOnePasswordVault, onepassword.Unlimited, nil)
	rig := ciphertest.NewRig(t, append(options, ciphertest.WithSecretStore(onepassword.Name, store, fields),
		ciphertest.WithSecretsPrefix(testOnePasswordPrefix), ciphertest.WithRereadBudget(onepassword.RereadBudget))...)
	stores := newTestStores(t)
	onepasswordtest.Use(t, &stores.onepassword, fake, onepassword.OpAccount{Email: rigOperator})
	// titled is every item of the vault whose title is the one a session asks for as name.
	titled := func(name string) []onepassword.Item {
		var items []onepassword.Item
		for _, item := range fake.Items() {
			if item.Title == onePasswordE2ETitle(t, testOnePasswordPrefix, name) {
				items = append(items, item)
			}
		}
		return items
	}
	return rig, e2eStore{
		put: put,
		remove: func(name string) {
			for _, item := range titled(name) {
				fake.Remove(item.ID)
			}
		},
		listed: func(name string) bool {
			overviews, err := fake.List(context.Background())
			if err != nil {
				t.Fatalf("list the fake vault: %v", err)
			}
			for _, o := range overviews {
				if o.Title == onePasswordE2ETitle(t, testOnePasswordPrefix, name) {
					return true
				}
			}
			return false
		},
		value: func(name string) string {
			for _, item := range titled(name) {
				if held, ok := fake.Item(item.ID); ok && held.State == onepassword.StateActive {
					return held.Credential
				}
			}
			t.Fatalf("the fake vault holds no active item of %s", name)
			return ""
		},
		restores: false,
	}, stores
}
