package config

import (
	"strings"
	"testing"
)

func TestActorPilotSettingsRequireSingleProjectAndSession(t *testing.T) {
	const (
		account   = "actor-pilot@example-project.iam.gserviceaccount.com"
		registrar = "system:serviceaccount:example:watch"
		binding   = account + "=123456=pilot-uid=" + registrar + "=theorem-session"
		valid     = binding + "=TEST=ada@example.com=pilot-session=cipher"
	)
	for _, row := range []struct {
		name, entry, wantErr string
	}{
		{"one fixed session and project", valid, ""},
		{"missing fixed session", binding + "=TEST=ada@example.com==cipher", "BROKER_ACTOR_PILOT"},
		{"second project", valid + " " + binding + "=OTHER=ada@example.com=pilot-session=cipher", "requires one"},
		{"second session", valid + " " + binding + "=TEST=ada@example.com=other-session=cipher", "requires one"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_K8S_OIDC_ISSUER"] = "https://example.invalid/kubernetes"
			e["BROKER_K8S_OIDC_AUDIENCE"] = "cipher"
			e["BROKER_SERVICES"] = "example-watch=" + registrar
			e["BROKER_SERVICE_LOGINS"] = "example-watch=" + registrar
			e["BROKER_ACTOR_PILOT"] = row.entry
			got, err := Load(env(e))
			if row.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantErr) {
					t.Fatalf("pilot settings: %v; want refusal containing %q", err, row.wantErr)
				}
			} else if err != nil || got.ActorPilot == nil || got.ActorPilot.Session != "pilot-session" || got.ActorPilot.Project != "TEST" {
				t.Fatalf("pilot settings: %+v, %v; want project TEST and session pilot-session", got.ActorPilot, err)
			}
		})
	}
}
