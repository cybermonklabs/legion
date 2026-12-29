package google

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
)

func TestPilotGrantRequiresBindingAwareSettings(t *testing.T) {
	const account = "pilot-fixture@example-project.iam.gserviceaccount.com"
	const audience = "cipher-example-audience"
	const setting = account + "=123456=example-actor-uid=system:serviceaccount:example:watch=example-session=E2E=ada@example.com=pilot-session=" + audience
	for _, row := range []struct {
		name, audience, services string
	}{
		{name: "only pilot"},
		{name: "beside fleet", audience: audience, services: "example-fleet=example-fleet@example-project.iam.gserviceaccount.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			values := map[string]string{"BROKER_ACTOR_PILOT": setting, "BROKER_GOOGLE_OIDC_AUDIENCE": row.audience, "BROKER_VM_SERVICES": row.services}
			getenv := func(key string) string { return values[key] }
			legacy, err := loadConfig(getenv, func() (ServiceBindings, error) { return ParseServiceBindings(getenv) })
			if err != nil || legacy.Audience != row.audience {
				t.Fatalf("legacy parser of rendered config: audience %q, error %v", legacy.Audience, err)
			}
			for _, entry := range legacy.Machines {
				if entry.Account == account {
					t.Fatal("legacy parser found a pilot grant in the rendered config")
				}
			}
			parsed, err := LoadConfig(getenv)
			if err != nil {
				t.Fatal(err)
			}
			if err := parsed.Check(); err != nil {
				t.Fatalf("binding-aware startup validation: %v", err)
			}
			if parsed.exchangeAudience() != audience || parsed.Audience != row.audience || len(parsed.Machines) != len(legacy.Machines)+1 {
				t.Fatalf("binding-aware parser: exchange audience %q, legacy API audience %q, got %d machine entries after %d legacy entries",
					parsed.exchangeAudience(), parsed.Audience, len(parsed.Machines), len(legacy.Machines))
			}
			want := GoogleEntry{Account: account, Service: "actor-pilot", Project: "E2E", Person: "ada@example.com", Session: "pilot-session"}
			got := parsed.Machines[len(legacy.Machines)]
			if got.Account != want.Account || got.Service != want.Service || got.Project != want.Project || got.Person != want.Person || got.Session != want.Session {
				t.Errorf("pilot entry = %+v, want %+v", got, want)
			}
			mentions := parsed.Mentions(identity.Account{Kind: Kind, Address: account})
			if len(mentions) != 1 || mentions[0].Variable != "BROKER_ACTOR_PILOT" || mentions[0].Person != want.Person {
				t.Errorf("pilot account mentions = %+v; want one BROKER_ACTOR_PILOT entry for %q", mentions, want.Person)
			}
		})
	}
	for _, row := range []struct {
		name, audience, services, pilot, want string
	}{
		{"legacy duplicate", audience, "pilot=" + account, setting, "BROKER_VM_SERVICES"},
		{"other audience", "other", "", setting, "audience"},
		{"second pilot", "", "", setting + " " + setting, "one"},
		{"multiple projects", "", "", strings.Replace(setting, "=E2E=", "=E2E,OTHER=", 1), "the entry's project"},
	} {
		t.Run(row.name, func(t *testing.T) {
			values := map[string]string{"BROKER_ACTOR_PILOT": row.pilot, "BROKER_GOOGLE_OIDC_AUDIENCE": row.audience, "BROKER_VM_SERVICES": row.services}
			_, err := LoadConfig(func(key string) string { return values[key] })
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("pilot settings: error %v, want refusal containing %q", err, row.want)
			}
		})
	}
}
