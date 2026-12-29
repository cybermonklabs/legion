package secretstore_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

type alphaOptions struct{ dial string }

func (alphaOptions) StoreID() string { return "alpha" }

type betaOptions struct{}

func (betaOptions) StoreID() string { return "beta" }

type impostor struct{}

func (impostor) StoreID() string { return "alpha" }

// If this test fails because it is brittle, delete it.
func TestOptionsForAnswersAStoresOwnOptionsAndRefusesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	got, err := secretstore.OptionsFor[alphaOptions](secretstore.WriterOptions{Stores: []secretstore.StoreOptions{betaOptions{}, alphaOptions{dial: "fake"}}})
	if err != nil || got.dial != "fake" {
		t.Fatalf("OptionsFor of alpha's own options = %+v, %v; want them", got, err)
	}
	if got, err := secretstore.OptionsFor[alphaOptions](secretstore.WriterOptions{Stores: []secretstore.StoreOptions{betaOptions{}}}); err != nil || got != (alphaOptions{}) {
		t.Fatalf("OptionsFor with none for alpha = %+v, %v; want the zero options, the defaults", got, err)
	}
	if _, err := secretstore.OptionsFor[alphaOptions](secretstore.WriterOptions{Stores: []secretstore.StoreOptions{impostor{}}}); err == nil || !strings.Contains(err.Error(), "secretstore_test.impostor") || !strings.Contains(err.Error(), "secretstore_test.alphaOptions") {
		t.Fatalf("OptionsFor of another type under alpha's ID = %v; want a refusal naming both types", err)
	}
	if _, err := secretstore.OptionsFor[alphaOptions](secretstore.WriterOptions{Stores: []secretstore.StoreOptions{alphaOptions{}, alphaOptions{}}}); err == nil || !strings.Contains(err.Error(), "2 entries") {
		t.Fatalf("OptionsFor with two entries for alpha = %v; want a refusal", err)
	}
}
