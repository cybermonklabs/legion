package cipherclient

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestOwnKeyIdentityRefusesTheIdentitiesWhoseKeyIsNotTheProgramsOwn(t *testing.T) {
	t.Parallel()
	const program = "fixture-program"
	notOwnKey := map[string]bool{IdentityPane: true, IdentityDeviceLogin: true}
	raw, err := os.ReadFile("testdata/machine-identities.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus machineIdentities
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	var accepted []string
	refusals := map[string]string{}
	for _, identity := range corpus.Identities {
		env := map[string]string{IdentityVar: " " + identity.Kind + " ", "HOME": t.TempDir()}
		for _, variable := range identity.Variables {
			env[variable.Name] = variable.Example
		}
		getenv := func(name string) string { return env[name] }
		want, err := MachineIdentity(getenv)
		if err != nil || want == nil {
			t.Fatalf("MachineIdentity(%s) = %v, %v; want a source", identity.Kind, want, err)
		}
		got, err := OwnKeyIdentity(getenv, program)
		switch {
		case notOwnKey[identity.Kind]:
			if got != nil || err == nil {
				t.Errorf("OwnKeyIdentity(%s) = %v, %v; want a refusal", identity.Kind, got, err)
				continue
			}
			refusals[identity.Kind] = err.Error()
		case err != nil || got == nil || got.Describe() != want.Describe():
			t.Errorf("OwnKeyIdentity(%s) = %v, %v; want the source MachineIdentity gives", identity.Kind, got, err)
		default:
			accepted = append(accepted, identity.Kind)
		}
	}
	if len(refusals) != len(notOwnKey) || len(accepted) == 0 {
		t.Fatalf("the corpus gave %d refused and %d accepted identities; want both pane and device-login refused and at least one accepted", len(refusals), len(accepted))
	}
	for kind, text := range refusals {
		for _, part := range append([]string{program, IdentityVar + "=" + kind}, accepted...) {
			if !strings.Contains(text, part) {
				t.Errorf("OwnKeyIdentity(%s) refused with %q, which does not name %q", kind, text, part)
			}
		}
	}
}
