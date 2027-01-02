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
			selector := IdentityVar + "=" + identity.Kind
			first := ""
			for _, variable := range identity.Variables {
				source, err := MachineIdentity(getenv)
				if source != nil || err == nil || !strings.HasPrefix(err.Error(), variable.Name+" ") || !strings.HasSuffix(err.Error(), " "+selector) || strings.ContainsAny(err.Error(), "\r\n") {
					t.Fatalf("MachineIdentity with %v = %v, %v; want a one-line refusal that begins with %s and ends with %s", env, source, err, variable.Name, selector)
				}
				if first == "" {
					first = strings.Replace(err.Error(), variable.Name, identity.Variables[0].Name, 1)
				} else if got := strings.Replace(err.Error(), variable.Name, identity.Variables[0].Name, 1); got != first {
					t.Fatalf("MachineIdentity without %s = %q; want the refusal for every required variable alike, as %q", variable.Name, err, first)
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
	source, err := MachineIdentity(func(name string) string { return map[string]string{IdentityVar: "no-such-kind"}[name] })
	if source != nil || err == nil || !strings.HasPrefix(err.Error(), IdentityVar+" ") || strings.Contains(err.Error(), "no-such-kind") || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("MachineIdentity of a kind it does not know = %v, %v; want a one-line refusal that begins with %s and does not echo the kind", source, err, IdentityVar)
	}
	at := strings.Index(err.Error(), kinds[0]+", ")
	for i, kind := range kinds {
		next := strings.Index(err.Error()[max(at, 0):], kind)
		if at < 0 || next < 0 {
			t.Fatalf("MachineIdentity of a kind it does not know = %q; want it to list %q in the corpus order, from %s", err, kinds, kinds[0])
		}
		at += next + len(kind)
		if i < len(kinds)-2 && !strings.HasPrefix(err.Error()[at:], ", ") {
			t.Fatalf("MachineIdentity of a kind it does not know = %q; want the kinds listed with commas between them, as %q", err, kinds)
		}
	}
	if !strings.HasSuffix(err.Error(), " "+kinds[len(kinds)-1]) {
		t.Fatalf("MachineIdentity of a kind it does not know = %q; want it to end with the last kind, %s", err, kinds[len(kinds)-1])
	}
}
