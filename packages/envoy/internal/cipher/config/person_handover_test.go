package config

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
)

func TestASessionHandoverToAPersonNamesNoRegistrar(t *testing.T) {
	const (
		session = "01a294ea-93f5-736f-bfff-c003ea7fcb8f"
		machine = "google:dev-box@example-project.iam.gserviceaccount.com"
		person  = "person:ada@example.com"
	)
	entry := func(from, to, registrar string) string {
		text := `[{"session":"` + session + `","from":"` + from + `","to":"` + to + `"`
		if registrar != "" {
			text += `,"registrar":"` + registrar + `"`
		}
		return text + `}]`
	}
	for _, c := range []struct {
		name, value, refusal string
	}{
		{name: "a handover to a person", value: entry(machine, person, "")},
		{name: "a handover to a person that names a registrar", value: entry(machine, person, "system:serviceaccount:example-ns:example-daemon"), refusal: "names none"},
		{name: "a person whose login is not canonical", value: entry(machine, "person:Ada@Example.com", ""), refusal: "person:ada@example.com"},
		{name: "a person with no login", value: entry(machine, "person:", ""), refusal: "person:<login>"},
		{name: "a handover from a person to that person", value: entry(person, person, ""), refusal: "to itself"},
		{name: "a handover to a pod's account that names no registrar", value: entry(machine, "account:system:serviceaccount:example-ns:example-worker", ""), refusal: `missing the field "registrar"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := withK8sIssuer()
			e["BROKER_SESSION_HANDOVERS"] = c.value
			cfg, err := Load(env(e))
			if c.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), "BROKER_SESSION_HANDOVERS") || !strings.Contains(err.Error(), c.refusal) {
					t.Fatalf("Load(%s) = %v, want a refusal naming BROKER_SESSION_HANDOVERS and %q", c.value, err, c.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load(%s) = %v, want it loaded", c.value, err)
			}
			want := []oauthstore.SessionHandover{{Session: session, From: machine, To: person}}
			if len(cfg.SessionHandovers) != 1 || cfg.SessionHandovers[0] != want[0] {
				t.Fatalf("SessionHandovers = %+v, want %+v", cfg.SessionHandovers, want)
			}
		})
	}
}
