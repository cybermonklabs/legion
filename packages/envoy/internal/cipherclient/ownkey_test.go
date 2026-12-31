package cipherclient

import (
	"strings"
	"testing"
)

func TestOwnKeyIdentityRefusesTheIdentitiesWhoseKeyIsNotTheProgramsOwn(t *testing.T) {
	t.Parallel()
	const program = "fixture-program"
	accepted := map[string]map[string]string{
		IdentityKubernetes: {MachineTokenFileVar: "/fixture/token"},
		IdentityMetadata:   {MachineAudienceVar: "https://cipher.example"},
		IdentityPool: {
			MachineTokenFileVar: "/fixture/token", MachineAudienceVar: "https://cipher.example",
			PoolAudienceVar: "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/example/providers/example",
			PoolAccountVar:  "fleet@example.iam.gserviceaccount.com",
		},
		IdentityGitHubActions: {
			ActionsIDTokenRequestURLVar: "https://actions.example/token", ActionsIDTokenRequestTokenVar: "fixture-request-token",
			MachineAudienceVar: "https://cipher.example",
		},
	}
	for kind, extra := range accepted {
		env := map[string]string{IdentityVar: kind}
		for name, value := range extra {
			env[name] = value
		}
		getenv := func(name string) string { return env[name] }
		want, err := MachineIdentity(getenv)
		if err != nil || want == nil {
			t.Fatalf("MachineIdentity(%s) = %v, %v; want a source", kind, want, err)
		}
		got, err := OwnKeyIdentity(getenv, program)
		if err != nil || got == nil || got.Describe() != want.Describe() {
			t.Errorf("OwnKeyIdentity(%s) = %v, %v; want the source MachineIdentity gives", kind, got, err)
		}
	}
	for _, kind := range []string{"pane", " device-login "} {
		env := map[string]string{
			IdentityVar: kind, PaneRegistrarVar: "fixture-registrar", BrokerURLVar: "https://broker.example", "HOME": t.TempDir(),
		}
		getenv := func(name string) string { return env[name] }
		if source, err := MachineIdentity(getenv); err != nil || source == nil {
			t.Fatalf("MachineIdentity(%q) = %v, %v; want a source, so the refusal below is OwnKeyIdentity's own", kind, source, err)
		}
		source, err := OwnKeyIdentity(getenv, program)
		if source != nil || err == nil {
			t.Fatalf("OwnKeyIdentity(%q) = %v, %v; want a refusal", kind, source, err)
		}
		text := err.Error()
		for _, part := range []string{program, IdentityVar + "=" + strings.TrimSpace(kind)} {
			if !strings.Contains(text, part) {
				t.Errorf("OwnKeyIdentity(%q) refused with %q, which does not name %q", kind, text, part)
			}
		}
		for usable := range accepted {
			if !strings.Contains(text, usable) {
				t.Errorf("OwnKeyIdentity(%q) refused with %q, which does not offer %s, an identity it accepts", kind, text, usable)
			}
		}
	}
}
