package config

import (
	"strings"
	"testing"
)

func TestActorPilotSettingsRequireSingleProjectAndSession(t *testing.T) {
	const (
		account   = "actor-pilot@example-project.iam.gserviceaccount.com"
		registrar = "system:serviceaccount:example:watch"
		grant     = account + "=TEST=ada@example.com=pilot-session"
	)
	for _, row := range []struct {
		name, grants, wantErr string
	}{
		{"one fixed session and project", grant, ""},
		{"missing fixed session", account + "=TEST=ada@example.com", "dedicated BROKER_VM_EXCHANGE_ACCOUNTS entry"},
		{"second project", grant + " " + account + "=OTHER=ada@example.com=pilot-session", "names the service account " + account + " twice"},
		{"second session", grant + " " + account + "=TEST=ada@example.com=other-session", "names the service account " + account + " twice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_K8S_OIDC_ISSUER"] = "https://example.invalid/kubernetes"
			e["BROKER_K8S_OIDC_AUDIENCE"] = "cipher"
			e["BROKER_SERVICES"] = "example-watch=" + registrar
			e["BROKER_SERVICE_LOGINS"] = "example-watch=" + registrar
			e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "cipher"
			e["BROKER_VM_SERVICES"] = "pilot=" + account
			e["BROKER_VM_EXCHANGE_ACCOUNTS"] = row.grants
			e["BROKER_ACTOR_PILOT"] = account + "=123456=pilot-uid=" + registrar + "=theorem-session"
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
