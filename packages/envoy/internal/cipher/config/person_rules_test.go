// packages/envoy/internal/cipher/config/person_rules_test.go
package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

const (
	// personRuleValue is the one BROKER_POD_PERSON_RULES rule these tests load: an account
	// person-<name> in one of two role namespaces of the second cluster acts for
	// <name>@example.com. The first cluster's tokens are mapped to nobody by it.
	personRuleValue = `$1@example.com=^system:serviceaccount:(?:engineering|research):person-([a-z0-9-]+)$=second`
	// ruleAccount is an account the rule maps, and unruledAccount one of the same namespace it
	// does not: the control of each refusal below.
	ruleAccount    = "system:serviceaccount:engineering:person-ada"
	unruledAccount = "system:serviceaccount:engineering:robot"
)

// personRulesEnv is namedIssuersEnv with the person rule and the domain it maps people of.
func personRulesEnv() map[string]string {
	e := namedIssuersEnv()
	e["BROKER_POD_PERSON_RULES"] = personRuleValue
	e["BROKER_PERSON_DOMAIN"] = "example.com"
	return e
}

// TestPersonRulesAreRefusedInACluster: until the broker checks a rule's person against the roster
// group of the person's role namespace, no running broker maps people by rule. A broker in a
// cluster (KUBERNETES_SERVICE_HOST set, as Kubernetes sets it in every container) refuses to start
// with rules set, naming both variables. The control: the same rules outside a cluster load, and
// a broker in a cluster with no rules loads.
func TestPersonRulesAreRefusedInACluster(t *testing.T) {
	if _, err := Load(env(personRulesEnv())); err != nil {
		t.Fatalf("Load(the person rule, outside a cluster) = %v, want it loaded, so that the refusal below is the cluster's", err)
	}
	plain := namedIssuersEnv()
	plain["KUBERNETES_SERVICE_HOST"] = "34.118.224.1"
	if _, err := Load(env(plain)); err != nil {
		t.Fatalf("Load(no rule, in a cluster) = %v, want it loaded", err)
	}
	e := personRulesEnv()
	e["KUBERNETES_SERVICE_HOST"] = "34.118.224.1"
	cfg, err := Load(env(e))
	if err == nil {
		t.Fatalf("Load(the person rule, in a cluster) loaded with the person domain %q, want a refusal", cfg.PersonDomain)
	}
	for _, want := range []string{"BROKER_POD_PERSON_RULES", "KUBERNETES_SERVICE_HOST", "roster"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Load(the person rule, in a cluster) = %q, want it to name %s", err, want)
		}
	}
}

// TestPersonRulesRefuseWhatTheyCannotRead: an unanchored pattern, an issuer the broker does not
// name, rules beside one bare issuer URL or no issuer at all, and rules with no person domain each
// refuse the boot, naming the setting.
func TestPersonRulesRefuseWhatTheyCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(e map[string]string)
		says   string
	}{
		{
			name: "an unanchored pattern",
			change: func(e map[string]string) {
				e["BROKER_POD_PERSON_RULES"] = `$1@example.com=system:serviceaccount:engineering:person-([a-z0-9-]+)=second`
			},
			says: "anchored",
		},
		{
			name: "a pattern anchored at its start alone",
			change: func(e map[string]string) {
				e["BROKER_POD_PERSON_RULES"] = `$1@example.com=^system:serviceaccount:engineering:person-([a-z0-9-]+)=second`
			},
			says: "anchored",
		},
		{
			name: "an issuer BROKER_K8S_OIDC_ISSUER does not name",
			change: func(e map[string]string) {
				e["BROKER_POD_PERSON_RULES"] = strings.TrimSuffix(personRuleValue, "second") + "third"
			},
			says: `"third"`,
		},
		{
			name: "one bare issuer URL, which has no name",
			change: func(e map[string]string) {
				e["BROKER_K8S_OIDC_ISSUER"] = firstIssuer.URL
			},
			says: "one bare issuer URL",
		},
		{
			name:   "no person domain",
			change: func(e map[string]string) { delete(e, "BROKER_PERSON_DOMAIN") },
			says:   "BROKER_PERSON_DOMAIN",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := personRulesEnv()
			tc.change(e)
			cfg, err := Load(env(e))
			if err == nil {
				t.Fatalf("Load(%s) loaded with the person domain %q, want a refusal", tc.name, cfg.PersonDomain)
			}
			for _, want := range []string{"BROKER_POD_PERSON_RULES", tc.says} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(%s) = %q, want it to name %s", tc.name, err, want)
				}
			}
		})
	}
	e := namedIssuersEnv()
	e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "", ""
	e["BROKER_POD_PERSON_RULES"], e["BROKER_PERSON_DOMAIN"] = personRuleValue, "example.com"
	if cfg, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_POD_PERSON_RULES") {
		t.Fatalf("Load(rules with no cluster issuer) = person domain %q, %v; want a refusal naming BROKER_POD_PERSON_RULES", cfg.PersonDomain, err)
	}
}

// TestPersonRulesRefuseARuleOfAnAccountAnotherSettingNames: a rule whose pattern matches an
// account another setting names refuses the boot, naming the rule's setting, the account and the
// other setting, whatever issuer the other setting takes the account's tokens from. Each row's
// control is the same setting naming an account of the same namespace the rule does not match,
// which loads, so the refusal is the rule's.
func TestPersonRulesRefuseARuleOfAnAccountAnotherSettingNames(t *testing.T) {
	natsUser, natsIssuer, natsCurve, _ := natsSeeds(t)
	const worker = "system:serviceaccount:legion:legion-worker"
	for _, tc := range []struct {
		setting string
		name    string
		set     func(e map[string]string, account string)
	}{
		{"BROKER_POD_OPERATORS", "an exact BROKER_POD_OPERATORS entry", func(e map[string]string, account string) {
			e["BROKER_SERVICE_LOGINS"] = "person-exact=" + account + "=second"
			e["BROKER_POD_OPERATORS"] = "ada@example.com=" + account
		}},
		{"BROKER_SERVICE_LOGINS", "a BROKER_SERVICE_LOGINS entry", func(e map[string]string, account string) {
			e["BROKER_SERVICE_LOGINS"] = "example-service=" + account + "=first"
		}},
		{"BROKER_SERVICES", "a BROKER_SERVICES entry", func(e map[string]string, account string) {
			e["BROKER_SERVICES"] = "example-service=" + account
		}},
		{"BROKER_POD_REGISTRARS", "a BROKER_POD_REGISTRARS registrar", func(e map[string]string, account string) {
			e["BROKER_POD_REGISTRARS"] = account + "=" + worker
		}},
		{"BROKER_POD_REGISTRARS", "a BROKER_POD_REGISTRARS pod", func(e map[string]string, account string) {
			e["BROKER_POD_REGISTRARS"] = "system:serviceaccount:legion:legion-daemon=" + account
		}},
		{"BROKER_API_ACCOUNTS", "a BROKER_API_ACCOUNTS entry", func(e map[string]string, account string) {
			e["BROKER_API_ACCOUNTS"] = "dispatch=" + account
		}},
		{"BROKER_NATS_SERVICES", "a BROKER_NATS_SERVICES entry", func(e map[string]string, account string) {
			e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
			e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = natsUser, natsIssuer, natsCurve
			e["BROKER_NATS_SERVICES"] = "daemon/-/*=" + account
		}},
		{"BROKER_SESSION_ACCOUNT_PAIRS", "a BROKER_SESSION_ACCOUNT_PAIRS pair", func(e map[string]string, account string) {
			e["BROKER_SESSION_ACCOUNT_PAIRS"] = worker + "=" + account
		}},
		{"BROKER_SESSION_HANDOVERS", "a BROKER_SESSION_HANDOVERS entry", func(e map[string]string, account string) {
			e["BROKER_SESSION_HANDOVERS"] = `[{"session":"example-session","from":"person:grace@example.com","to":"` + kubernetes.Principal(account) + `","registrar":"system:serviceaccount:example-ns:example-daemon"}]`
		}},
		{"BROKER_EXCHANGE_ACCOUNTS", "a BROKER_EXCHANGE_ACCOUNTS entry", func(e map[string]string, account string) {
			e["BROKER_EXCHANGE_K8S_AUDIENCE"], e["BROKER_EXCHANGE_K8S_ISSUER"] = "dispatch", "first,second"
			e["BROKER_EXCHANGE_ACCOUNTS"] = account + "=EXAMPLE=ada@example.com=example-session=first"
		}},
		{"BROKER_EXCHANGE_READ_ACCOUNTS", "a BROKER_EXCHANGE_READ_ACCOUNTS entry", func(e map[string]string, account string) {
			e["BROKER_EXCHANGE_K8S_AUDIENCE"], e["BROKER_EXCHANGE_K8S_ISSUER"] = "dispatch", "first,second"
			e["BROKER_EXCHANGE_READ_ACCOUNTS"] = account + "=example-reader=example-read-session=first"
		}},
		{"BROKER_EXCHANGE_JOB_ACCOUNTS", "a BROKER_EXCHANGE_JOB_ACCOUNTS entry", func(e map[string]string, account string) {
			e["BROKER_EXCHANGE_K8S_AUDIENCE"], e["BROKER_EXCHANGE_K8S_ISSUER"] = "dispatch", "first,second"
			e["BROKER_EXCHANGE_JOB_ACCOUNTS"] = account + "=EXAMPLE=example-job=first"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control := personRulesEnv()
			tc.set(control, unruledAccount)
			if _, err := Load(env(control)); err != nil {
				t.Fatalf("Load(the rule beside %s naming %s, which it does not match) = %v, want it loaded, so that the refusal below is the rule's", tc.name, unruledAccount, err)
			}
			e := personRulesEnv()
			tc.set(e, ruleAccount)
			cfg, err := Load(env(e))
			if err == nil {
				t.Fatalf("Load(the rule beside %s naming %s) loaded with the person domain %q, want a refusal", tc.name, ruleAccount, cfg.PersonDomain)
			}
			for _, want := range []string{"BROKER_POD_PERSON_RULES", ruleAccount, tc.setting} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(the rule beside %s naming %s) = %q, want it to name %s", tc.name, ruleAccount, err, want)
				}
			}
		})
	}
}

// TestNoOtherSettingNamesThePersonLoginService: the service every rule-matched account logs in
// as is no login, no bound service and no owner a secret may name, so a BROKER_SERVICE_LOGINS or
// BROKER_SERVICES entry naming it refuses the boot, with person rules and without them.
func TestNoOtherSettingNamesThePersonLoginService(t *testing.T) {
	for _, tc := range []struct{ setting, entry string }{
		{"BROKER_SERVICE_LOGINS", "person=" + unruledAccount},
		{"BROKER_SERVICES", "person=" + unruledAccount},
	} {
		for _, base := range []struct {
			name string
			env  func() map[string]string
		}{{"with person rules", personRulesEnv}, {"without person rules", namedIssuersEnv}} {
			e := base.env()
			e[tc.setting] = tc.entry
			cfg, err := Load(env(e))
			if err == nil {
				t.Errorf("Load(%s=%s, %s) = logins %v, services %v; want a refusal", tc.setting, tc.entry, base.name, cfg.ServiceLogins, cfg.ServicesByAccount)
				continue
			}
			for _, want := range []string{tc.setting, `"person"`} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(%s=%s, %s) = %q, want it to name %s", tc.setting, tc.entry, base.name, err, want)
				}
			}
		}
	}
}
