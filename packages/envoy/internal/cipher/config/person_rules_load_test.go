// packages/envoy/internal/cipher/config/person_rules_load_test.go
package config

import "testing"

// TestPersonRulesLoad: the rule loads with the person domain, and the loaded rules map an
// account of its pattern from its issuer to the person the template spells, and the same account
// from the other issuer to nobody. A domain beside rules and no container kind loads too.
func TestPersonRulesLoad(t *testing.T) {
	cfg, err := Load(env(personRulesEnv()))
	if err != nil {
		t.Fatalf("Load(the person rule) = %v, want it loaded", err)
	}
	if len(cfg.PersonRules.List) != 1 || cfg.PersonRules.List[0].Text != personRuleValue || cfg.PersonRules.Domain != "example.com" || cfg.PersonDomain != "example.com" {
		t.Fatalf("Load(the person rule) = rules %+v, domain %q; want the one rule and example.com", cfg.PersonRules, cfg.PersonDomain)
	}
	if got := cfg.PersonRules.PersonOf(secondIssuer.Name, ruleAccount); got != "ada@example.com" {
		t.Errorf("PersonOf(%s, %s) = %q, want ada@example.com", secondIssuer.Name, ruleAccount, got)
	}
	if got := cfg.PersonRules.PersonOf(firstIssuer.Name, ruleAccount); got != "" {
		t.Errorf("PersonOf(%s, %s) = %q, want nobody: the rule names the second cluster alone", firstIssuer.Name, ruleAccount, got)
	}
	if unset, err := Load(env(namedIssuersEnv())); err != nil || len(unset.PersonRules.List) != 0 {
		t.Fatalf("Load(no rule) = %+v, %v, want no rule", unset.PersonRules, err)
	}
}
