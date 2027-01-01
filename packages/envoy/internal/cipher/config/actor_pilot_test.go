package config

import (
	"strings"
	"testing"
)

func TestActorPilotSettingsRequireSingleProjectAndSession(t *testing.T) {
	const (
		account   = "actor-pilot@example-project.iam.gserviceaccount.com"
		registrar = "system:serviceaccount:example:watch"
		binding   = account + "=123456=pilot-uid=" + registrar + "=example-session"
		valid     = binding + "=TEST=ada@example.com=pilot-session=cipher"
	)
	for _, row := range []struct {
		name, entry, wantErr string
	}{
		{"one fixed session and project", valid, ""},
		{"missing fixed session", binding + "=TEST=ada@example.com==cipher", "BROKER_ACTOR_PILOT"},
		{"an owner that no context can carry", strings.Replace(valid, "=example-session=", "=Example_Session=", 1), "requires an owner"},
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

func TestActorPilotCannotSupplyAnotherGoogleUse(t *testing.T) {
	const account = "actor-pilot@example-project.iam.gserviceaccount.com"
	const registrar = "system:serviceaccount:example:watch"
	for _, row := range []struct {
		name, legacyAudience, apis, nats, holdReaders, panes, want string
	}{
		{"pilot API account", "cipher", "listener=google:" + account, "", "", "", "BROKER_ACTOR_PILOT must not be listed in BROKER_API_ACCOUNTS"},
		{"pilot NATS edge listener", "cipher", "", "edge-listener/edge/TEST=google:" + account, "", "", "BROKER_ACTOR_PILOT must not be listed in BROKER_NATS_SERVICES"},
		{"pilot hold reader", "cipher", "", "", "google:" + account, "", "BROKER_ACTOR_PILOT must not be listed in BROKER_NATS_HOLD_READERS"},
		{"other Google hold reader", "cipher", "", "", "google:other-account@example-project.iam.gserviceaccount.com", "", ""},
		{"pilot pane registrar", "cipher", "", "", "", "google:" + account, "BROKER_ACTOR_PILOT must not be listed in BROKER_PANE_REGISTRARS"},
		{"other Google pane registrar", "cipher", "", "", "", "google:other-account@example-project.iam.gserviceaccount.com", ""},
		{"other Google API account without its own audience", "", "listener=google:other-account@example-project.iam.gserviceaccount.com", "", "", "", "needs BROKER_GOOGLE_OIDC_AUDIENCE"},
		{"other Google API account with its own audience", "cipher", "listener=google:other-account@example-project.iam.gserviceaccount.com", "", "", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := validEnv()
			e["BROKER_K8S_OIDC_ISSUER"] = "https://example.invalid/kubernetes"
			e["BROKER_K8S_OIDC_AUDIENCE"] = "cipher"
			e["BROKER_SERVICES"] = "example-watch=" + registrar
			e["BROKER_SERVICE_LOGINS"] = "example-watch=" + registrar
			e["BROKER_ACTOR_PILOT"] = account + "=123456=pilot-uid=" + registrar + "=example-session=TEST=ada@example.com=pilot-session=cipher"
			e["BROKER_GOOGLE_OIDC_AUDIENCE"], e["BROKER_API_ACCOUNTS"], e["BROKER_NATS_SERVICES"] = row.legacyAudience, row.apis, row.nats
			e["BROKER_NATS_HOLD_READERS"], e["BROKER_PANE_REGISTRARS"] = row.holdReaders, row.panes
			_, err := Load(env(e))
			if row.want == "" && err != nil || row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
				t.Fatalf("configuration returned %v; want %q", err, row.want)
			}
		})
	}
}
