package core

import (
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
)

func TestTheKeysOfAKeptRefusalAreThoseOfEachOfItsTexts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		want       []string
	}{
		{"in a list inside an object", `{"error":"no","held":{"by":["OPEN-1",{"key":"VAULT-2"}]}}`, []string{"OPEN-1", "VAULT-2"}},
		{"as the name of a member alone", `{"error":"no","VAULT-2":{"OPEN-1":true}}`, nil},
		{"two times", `{"error":"VAULT-2 waits for VAULT-2"}`, []string{"VAULT-2", "VAULT-2"}},
		{"in each of two texts", `{"error":"VAULT-2","other":"VAULT-2"}`, []string{"VAULT-2", "VAULT-2"}},
		{"in what the write changed and in its steps", `{"changed":["OPEN-1"],"error":"VAULT-2","steps":[{"key":"OPEN-3"}]}`, []string{"VAULT-2"}},
		{"in members of those names one level down", `{"held":{"changed":["OPEN-1"],"steps":"OPEN-3"}}`, []string{"OPEN-1", "OPEN-3"}},
		{"with an escaped letter", `{"error":"\u0056AULT-2 waits"}`, []string{"VAULT-2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got, err := issueKeysIn([]byte(row.body), "changed", "steps"); err != nil || !slices.Equal(got, row.want) {
				t.Errorf("the keys of %s are %q (%v), want %q", row.body, got, err, row.want)
			}
		})
	}
	for kept, want := range map[refusalform.Form][]string{
		refusalform.V2:        {"OPEN-1", "OPEN-3"},
		refusalform.V2Problem: {"OPEN-1", "VAULT-2"},
	} {
		t.Run(fmt.Sprintf("without the steps of the invocation, in the form %d", kept), func(t *testing.T) {
			t.Parallel()
			const body = `{"error":"OPEN-1","steps":[{"key":"VAULT-2"}],"invocation_steps":[{"key":"OPEN-3"}]}`
			if got, err := readKeptRefusalDetails([]byte(body), kept); err != nil || !slices.Equal(got.named, want) {
				t.Errorf("the keys of %s are %q (%v), want %q", body, got.named, err, want)
			}
		})
	}
	t.Run("in a body that ends early", func(t *testing.T) {
		t.Parallel()
		if got, err := issueKeysIn([]byte(`{"error":"OPEN-1","held":["VAULT-2"`), "changed", "steps"); err == nil {
			t.Errorf("a body that ends early has the keys %q and no error", got)
		}
	})
}
