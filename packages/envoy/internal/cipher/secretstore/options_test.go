package secretstore_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// alphaOptions and betaOptions stand for two stores' own options types.
type alphaOptions struct{ dial string }

func (alphaOptions) StoreID() string { return "alpha" }

type betaOptions struct{}

func (betaOptions) StoreID() string { return "beta" }

// impostor claims alpha's ID with a type of its own.
type impostor struct{}

func (impostor) StoreID() string { return "alpha" }

// TestOptionsForAnswersAStoresOwnOptionsAndRefusesWhatItCannotUse: a store reads its own options
// by its ID, and the zero value, its production defaults, where none are given; options under its
// ID of another type, or two entries for it, are refused naming what was given, never ignored.
func TestOptionsForAnswersAStoresOwnOptionsAndRefusesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	got, err := secretstore.OptionsFor[alphaOptions](secretstore.WriterOptions{Stores: []secretstore.StoreOptions{betaOptions{}, alphaOptions{dial: "fake"}}}, "alpha")
	if err != nil || got.dial != "fake" {
		t.Fatalf("OptionsFor of alpha's own options = %+v, %v; want them", got, err)
	}
	if got, err := secretstore.OptionsFor[alphaOptions](secretstore.WriterOptions{Stores: []secretstore.StoreOptions{betaOptions{}}}, "alpha"); err != nil || got != (alphaOptions{}) {
		t.Fatalf("OptionsFor with none for alpha = %+v, %v; want the zero options, the defaults", got, err)
	}
	if _, err := secretstore.OptionsFor[alphaOptions](secretstore.WriterOptions{Stores: []secretstore.StoreOptions{impostor{}}}, "alpha"); err == nil || !strings.Contains(err.Error(), "secretstore_test.impostor") || !strings.Contains(err.Error(), "secretstore_test.alphaOptions") {
		t.Fatalf("OptionsFor of another type under alpha's ID = %v; want a refusal naming both types", err)
	}
	if _, err := secretstore.OptionsFor[alphaOptions](secretstore.WriterOptions{Stores: []secretstore.StoreOptions{alphaOptions{}, alphaOptions{}}}, "alpha"); err == nil || !strings.Contains(err.Error(), "2 entries") {
		t.Fatalf("OptionsFor with two entries for alpha = %v; want a refusal", err)
	}
}

// TestCheckStoresRefusesOptionsForAStoreTheBuildDoesNotHold: options under an ID no store of the
// build has, a misspelled one, would reach no writer, so they are refused naming the ID.
// Control: options for held stores pass.
func TestCheckStoresRefusesOptionsForAStoreTheBuildDoesNotHold(t *testing.T) {
	t.Parallel()
	held := []string{"alpha", "beta"}
	if err := (secretstore.WriterOptions{Stores: []secretstore.StoreOptions{alphaOptions{}, betaOptions{}}}).CheckStores(held); err != nil {
		t.Fatalf("control: options for held stores = %v", err)
	}
	if err := (secretstore.WriterOptions{Stores: []secretstore.StoreOptions{betaOptions{}}}).CheckStores([]string{"alpha"}); err == nil || !strings.Contains(err.Error(), `"beta"`) {
		t.Fatalf("options for a store the build does not hold = %v; want a refusal naming it", err)
	}
	if err := (secretstore.WriterOptions{Stores: []secretstore.StoreOptions{nil}}).CheckStores(held); err == nil {
		t.Fatal("a nil entry was accepted")
	}
}
