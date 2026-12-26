package none_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/none"
)

func refusedNamingTheSetting(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "BROKER_SECRETS_STORE=none") || !strings.Contains(err.Error(), "the auth service on this machine keeps no secrets") {
		t.Errorf("%s = %v, want a refusal naming BROKER_SECRETS_STORE=none and saying the auth service on this machine keeps no secrets", what, err)
	}
}

func TestTheStoreOfNoSecretListsNoneAndRefusesEachNamedSecret(t *testing.T) {
	b := none.Backend{}
	if b.Development() {
		t.Error("Development() = true, want false: production's start checks stay on for a broker that keeps no secrets")
	}
	cfg, err := b.ParseConfig(policytest.Prefix, func(string) string { return "" })
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	opened, err := b.OpenStore(t.Context(), cfg, secretstore.OpenEnv{})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if opened.Writer != nil {
		t.Errorf("OpenStore answered a broker writer %v, want none: the broker writes no secret into a store that keeps none", opened.Writer)
	}
	store := opened.Store
	if listings, err := store.List(t.Context(), policytest.Prefix, secretstore.ReadOptions{}); err != nil || len(listings) != 0 {
		t.Errorf("List = %v, %v; want no secret and no error", listings, err)
	}
	id := policytest.ID("EXAMPLE_KEY")
	_, err = store.Read(t.Context(), id, secretstore.ReadOptions{})
	refusedNamingTheSetting(t, "Read", err)
	if !errors.Is(err, secretstore.ErrNotFound) {
		t.Errorf("Read = %v, want it to answer secretstore.ErrNotFound: the store holds no such secret, and its answer is no outage", err)
	}
	_, err = store.Describe(t.Context(), id, secretstore.ReadOptions{})
	refusedNamingTheSetting(t, "Describe", err)
	if !errors.Is(err, secretstore.ErrNotFound) {
		t.Errorf("Describe = %v, want it to answer secretstore.ErrNotFound", err)
	}
	_, err = b.OpenWriter(t.Context(), secretstore.Settings{Store: none.Name, Prefix: policytest.Prefix}, secretstore.WriterOptions{})
	refusedNamingTheSetting(t, "OpenWriter", err)
}

func TestThePolicyLoadsEmptyOverTheStoreOfNoSecret(t *testing.T) {
	opened, err := none.Backend{}.OpenStore(t.Context(), nil, secretstore.OpenEnv{})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	loader := policytest.Loader(opened.Store)
	if _, err := loader.Load(t.Context()); err != nil {
		t.Fatalf("Load = %v, want the broker's policy loaded with no secret", err)
	}
	lookup, err := loader.LoadOne(t.Context(), "EXAMPLE_KEY")
	if err != nil || lookup.Reason != policy.ReasonAbsent {
		t.Errorf("LoadOne(EXAMPLE_KEY) = %+v, %v; want the secret absent, with no error", lookup, err)
	}
}
