package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
)

//nolint:paralleltest // this rig sets the environment and swaps openSecretBackend.
func TestSecretListAndShowNameEveryDuplicateSource(t *testing.T) {
	s := newOnePasswordTypeStore(t)
	startSecretBrokerWith(t, onePasswordSettings(), s.servedBy(t))
	s.put(t, "DUPLICATE_KEY", ownerTier("ada@example.com", policy.TierAgent), "first-private-value")
	first, _ := s.item(t, "DUPLICATE_KEY")
	second := s.rig.fake.Hold(onepassword.Item{Title: first.Title, Credential: "second-private-value", Cipher: ownerTier("ada@example.com", policy.TierAgent)})
	want := []string{onepassword.Source(testOnePasswordVault, first.ID), onepassword.Source(testOnePasswordVault, second.ID)}
	for _, form := range []string{"list", "show"} {
		for _, asJSON := range []bool{false, true} {
			t.Run(form+map[bool]string{false: " text", true: " JSON"}[asJSON], func(t *testing.T) {
				args := []string{form}
				if form == "show" {
					args = append(args, "DUPLICATE_KEY")
				}
				if asJSON {
					args = append(args, "--json")
				}
				out, stderr, code := runSecretOn(t, s.stores(), args...)
				if code != 0 {
					t.Fatalf("read-only command refused: exit %d: %s", code, stderr)
				}
				for _, value := range []string{"first-private-value", "second-private-value"} {
					if strings.Contains(out+stderr, value) {
						t.Fatal("read-only command printed a value")
					}
				}
				if asJSON {
					var rows []struct {
						Name       string   `json:"name"`
						Duplicates []string `json:"duplicates"`
					}
					if form == "show" {
						rows = append(rows, struct {
							Name       string   `json:"name"`
							Duplicates []string `json:"duplicates"`
						}{})
						if err := json.Unmarshal([]byte(out), &rows[0]); err != nil {
							t.Fatal(err)
						}
					} else if err := json.Unmarshal([]byte(out), &rows); err != nil {
						t.Fatal(err)
					}
					if len(rows) != 1 || rows[0].Name != "DUPLICATE_KEY" || !slices.Equal(rows[0].Duplicates, want) {
						t.Fatalf("duplicate mark and sources missing: %s", out)
					}
				} else {
					for _, text := range append([]string{"name-duplicated"}, want...) {
						if !strings.Contains(out+stderr, text) {
							t.Errorf("missing %q: stdout %q stderr %q", text, out, stderr)
						}
					}
				}
			})
		}
	}
}
