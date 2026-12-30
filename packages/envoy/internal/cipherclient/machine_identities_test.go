package cipherclient

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

type machineIdentities struct {
	Identities []struct {
		Kind      string   `json:"kind"`
		Clients   []string `json:"clients"`
		Variables []struct {
			Name    string `json:"name"`
			Example string `json:"example"`
		} `json:"variables"`
	} `json:"identities"`
}

func TestEveryMachineIdentityReadsTheCorpusVariablesInOrder(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/machine-identities.json")
	if err != nil {
		t.Fatalf("read the machine identity corpus: %v", err)
	}
	var corpus machineIdentities
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatalf("read the machine identity corpus: %v", err)
	}
	var kinds []string
	for _, identity := range corpus.Identities {
		if !slices.Contains(identity.Clients, "go") {
			continue
		}
		kinds = append(kinds, identity.Kind)
		t.Run(identity.Kind, func(t *testing.T) {
			env := map[string]string{IdentityVar: identity.Kind, "HOME": t.TempDir()}
			getenv := func(name string) string { return env[name] }
			for _, variable := range identity.Variables {
				want := variable.Name + " is required by " + IdentityVar + "=" + identity.Kind
				if source, err := MachineIdentity(getenv); err == nil || err.Error() != want {
					t.Fatalf("MachineIdentity with %v = %v, %v; want %q", env, source, err, want)
				}
				env[variable.Name] = variable.Example
			}
			if source, err := MachineIdentity(getenv); err != nil || source == nil {
				t.Fatalf("MachineIdentity with %v = %v, %v; want the identity built", env, source, err)
			}
		})
	}
	if len(kinds) == 0 {
		t.Fatal("the machine identity corpus names no kind this client takes")
	}
	if len(kinds) != len(corpus.Identities) {
		t.Fatal("the corpus must run every identity against the Go client")
	}
	listed := strings.Join(kinds[:len(kinds)-1], ", ") + " or " + kinds[len(kinds)-1]
	want := IdentityVar + " names no identity this machine can prove; it takes " + listed
	if _, err := MachineIdentity(func(name string) string { return map[string]string{IdentityVar: "no-such-kind"}[name] }); err == nil || err.Error() != want {
		t.Errorf("MachineIdentity of a kind it does not know = %v; want %q", err, want)
	}
}
