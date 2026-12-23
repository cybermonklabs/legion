// packages/envoy/internal/cipher/config/person_containers_test.go
package config

import (
	"strings"
	"testing"
)

// personKinds is one container kind a deployment declares, as BROKER_PERSON_CONTAINERS writes it.
const personKinds = `[{"kind": "githubtoken", "type": "", "tiers": ["agent", "human"]}]`

// TestPersonContainersLoadOnlyWithTheirDomain: the container kinds load beside the domain whose
// people own them, and each half alone, a domain that is no lowercase domain name and a kind the
// parser refuses each refuse the start, naming what to set.
// If this test fails because it is brittle, delete it.
func TestPersonContainersLoadOnlyWithTheirDomain(t *testing.T) {
	e := withK8sIssuer()
	e["BROKER_PERSON_CONTAINERS"] = personKinds
	e["BROKER_PERSON_DOMAIN"] = "example.com"
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load with both settings: %v", err)
	}
	if cfg.PersonDomain != "example.com" || len(cfg.PersonContainers) != 1 || cfg.PersonContainers[0].Kind != "githubtoken" {
		t.Fatalf("Load read the domain %q and kinds %+v, want example.com and githubtoken", cfg.PersonDomain, cfg.PersonContainers)
	}
	for _, c := range []struct {
		name               string
		containers, domain string
		says               []string
	}{
		{"kinds with no domain", personKinds, "", []string{"BROKER_PERSON_CONTAINERS needs BROKER_PERSON_DOMAIN"}},
		{"a domain with no kinds", "", "example.com", []string{"BROKER_PERSON_DOMAIN is set", "BROKER_PERSON_CONTAINERS"}},
		{"a domain in capitals", personKinds, "Example.com", []string{"BROKER_PERSON_DOMAIN must be one lowercase domain name", "Example.com"}},
		{"an email for a domain", personKinds, "ada@example.com", []string{"BROKER_PERSON_DOMAIN must be one lowercase domain name"}},
		{"a kind the parser refuses", `[{"kind": "git-hub", "type": "", "tiers": ["agent"]}]`, "example.com", []string{"BROKER_PERSON_CONTAINERS", "one lowercase word"}},
	} {
		e := withK8sIssuer()
		e["BROKER_PERSON_CONTAINERS"] = c.containers
		e["BROKER_PERSON_DOMAIN"] = c.domain
		_, err := Load(env(e))
		if err == nil {
			t.Errorf("%s: Load succeeded, want a refusal", c.name)
			continue
		}
		for _, want := range c.says {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: refusal %q does not say %q", c.name, err, want)
			}
		}
	}
}
