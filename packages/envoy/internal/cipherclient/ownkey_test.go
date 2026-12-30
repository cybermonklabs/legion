package cipherclient

import (
	"strings"
	"testing"
)

func TestOwnKeyIdentityRefusesTheIdentitiesWhoseKeyIsNotTheProgramsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind  string
		parts []string
	}{
		{kind: "pane", parts: []string{"AGENT_SECRETS_MACHINE_IDENTITY=pane names this tmux pane's", "key and session the Legion daemon registered for the pane"}},
		{kind: " device-login ", parts: []string{"AGENT_SECRETS_MACHINE_IDENTITY=device-login names this machine's device login", "the login's own key"}},
	} {
		env := map[string]string{
			IdentityVar: row.kind, PaneRegistrarVar: "fixture-registrar", BrokerURLVar: "https://broker.example", "HOME": t.TempDir(),
		}
		if source, err := MachineIdentity(func(name string) string { return env[name] }); err != nil || source == nil {
			t.Fatalf("MachineIdentity(%q) = %v, %v; want a source, so the refusal below is OwnKeyIdentity's own", row.kind, source, err)
		}
		source, err := OwnKeyIdentity(func(name string) string { return env[name] }, "fixture-program")
		if source != nil || err == nil {
			t.Fatalf("OwnKeyIdentity(%q) = %v, %v; want a refusal", row.kind, source, err)
		}
		for _, part := range append(row.parts, "fixture-program proves its trades with a key of its own", "unset it for fixture-program", "kubernetes, metadata, pool or github-actions") {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("OwnKeyIdentity(%q) refused with %q, which does not say %q", row.kind, err, part)
			}
		}
	}
	env := map[string]string{IdentityVar: IdentityKubernetes, MachineTokenFileVar: "/fixture/token"}
	source, err := OwnKeyIdentity(func(name string) string { return env[name] }, "fixture-program")
	if err != nil || source == nil || !strings.Contains(source.Describe(), "projected service-account token") {
		t.Errorf("OwnKeyIdentity(kubernetes) = %v, %v; want the projected token source MachineIdentity gives", source, err)
	}
}
