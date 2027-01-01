package config

import (
	"maps"
	"strings"
	"testing"
	"time"
)

func personPodsEnv() map[string]string {
	e := namedIssuersEnv()
	maps.Copy(e, map[string]string{
		"BROKER_PERSON_ROSTER_GROUPS": "engineering=engineering@example.com research=research@example.com",
		"BROKER_PERSON_POD_ISSUER":    secondIssuer.Name,
		"BROKER_PERSON_POD_API":       "https://central.cluster.example",
		"BROKER_PERSON_POD_ACCOUNT":   "pod-reader@example-project.iam.gserviceaccount.com",
		"BROKER_PERSON_DOMAIN":        "example.com",
		"BROKER_DIRECTORY_ACCOUNT":    "group-reader@example-project.iam.gserviceaccount.com",
	})
	return e
}

func TestPersonPodSettingsLoad(t *testing.T) {
	e := personPodsEnv()
	e["BROKER_PERSON_POD_API"] = "https://central.cluster.example/"
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load(the person pods' settings) = %v", err)
	}
	if len(cfg.PersonRosters) != 2 || cfg.PersonRosters["engineering"] != "engineering@example.com" || cfg.PersonRosters["research"] != "research@example.com" {
		t.Errorf("PersonRosters = %v, want engineering and research", cfg.PersonRosters)
	}
	if cfg.PersonPodIssuer != secondIssuer.Name || cfg.PersonPodAPI != "https://central.cluster.example" ||
		cfg.PersonPodAccount != "pod-reader@example-project.iam.gserviceaccount.com" || cfg.PersonDomain != "example.com" {
		t.Errorf("Load = issuer %q, API %q, account %q, domain %q; want the settings as given", cfg.PersonPodIssuer, cfg.PersonPodAPI, cfg.PersonPodAccount, cfg.PersonDomain)
	}
	if cfg, err := Load(env(namedIssuersEnv())); err != nil || cfg.PersonRosters != nil {
		t.Fatalf("Load(no person pods' settings) = %v, %v; want none", cfg.PersonRosters, err)
	}
}

func TestPersonPodAttestationCutoffs(t *testing.T) {
	const setting = "BROKER_PERSON_POD_ATTESTED_AFTER"
	cutoff := time.Unix(1_800_000_000, 0).UTC()
	stamp := cutoff.Format(time.RFC3339)
	e := personPodsEnv()
	cfg, err := Load(env(e))
	if err != nil || len(cfg.PersonPodAttestedAfter) != 0 {
		t.Fatalf("Load(without %s): %v, %v; want attestation disabled", setting, cfg.PersonPodAttestedAfter, err)
	}
	e[setting] = "engineering=" + stamp
	cfg, err = Load(env(e))
	if err != nil || len(cfg.PersonPodAttestedAfter) != 1 || !cfg.PersonPodAttestedAfter["engineering"].Equal(cutoff) {
		t.Fatalf("Load(%s): %v, %v; want the cutoff only for engineering", setting, cfg.PersonPodAttestedAfter, err)
	}
	for _, value := range []string{"default=" + stamp, "engineering=not-a-time", "engineering", "engineering=" + stamp + " engineering=" + stamp} {
		e[setting] = value
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), setting) {
			t.Errorf("Load(%s=%q): %v; want a refusal naming %s", setting, value, err, setting)
		}
	}
	e = namedIssuersEnv()
	e[setting] = "engineering=" + stamp
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), setting) {
		t.Errorf("Load(%s without a roster): %v; want a refusal naming %s", setting, err, setting)
	}
}

func TestSessionMoveLegacyAccountMustBeABareSubject(t *testing.T) {
	t.Parallel()
	const setting = "BROKER_LEGACY_SESSION_MOVE_ACCOUNT"
	const account = "system:serviceaccount:example-legacy:example-session"
	for _, value := range []string{"", account, "account:" + account, "service:" + account, account + " ", account + " " + account} {
		e := personPodsEnv()
		e[setting] = value
		cfg, err := Load(env(e))
		if value == "" || value == account {
			if err != nil || cfg.SessionMoveLegacyAccount != value {
				t.Errorf("Load(%s=%q) = %q, %v; want it accepted as the legacy account", setting, value, cfg.SessionMoveLegacyAccount, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), setting) {
			t.Errorf("Load(%s=%q): %v; want a refusal naming %s", setting, value, err, setting)
		}
	}
}

// A release before the move ended the legacy account's tokens read BROKER_SESSION_MOVE_LEGACY_ACCOUNT, so a broker
// rolled back to one of them moves nothing under BROKER_LEGACY_SESSION_MOVE_ACCOUNT. The old name, left set
// alone, moves nothing here either, and is not refused: a stack that renames the setting after the
// release starts keeps its brokers up with moves off.
func TestTheOldNameOfTheLegacyMoveSettingMovesNothing(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-legacy:example-session"
	for _, value := range []string{account, "account:" + account} {
		e := personPodsEnv()
		e["BROKER_SESSION_MOVE_LEGACY_ACCOUNT"] = value
		cfg, err := Load(env(e))
		if err != nil || cfg.SessionMoveLegacyAccount != "" {
			t.Errorf("Load(BROKER_SESSION_MOVE_LEGACY_ACCOUNT=%q) = %q, %v; want it loaded with no legacy account", value, cfg.SessionMoveLegacyAccount, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestPersonPodSettingsRefuseWhatTheyCannotServe(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(e map[string]string)
		says   []string
	}{
		{"no issuer", func(e map[string]string) { delete(e, "BROKER_PERSON_POD_ISSUER") }, []string{"BROKER_PERSON_ROSTER_GROUPS", "BROKER_PERSON_POD_ISSUER"}},
		{"no API server", func(e map[string]string) { delete(e, "BROKER_PERSON_POD_API") }, []string{"BROKER_PERSON_ROSTER_GROUPS", "BROKER_PERSON_POD_API"}},
		{"no account", func(e map[string]string) { delete(e, "BROKER_PERSON_POD_ACCOUNT") }, []string{"BROKER_PERSON_ROSTER_GROUPS", "BROKER_PERSON_POD_ACCOUNT"}},
		{"no directory account", func(e map[string]string) { delete(e, "BROKER_DIRECTORY_ACCOUNT") }, []string{"BROKER_PERSON_ROSTER_GROUPS", "BROKER_DIRECTORY_ACCOUNT"}},
		{"no person domain", func(e map[string]string) { delete(e, "BROKER_PERSON_DOMAIN") }, []string{"BROKER_PERSON_ROSTER_GROUPS", "BROKER_PERSON_DOMAIN"}},
		{"the issuer with no rosters", func(e map[string]string) { onlyCluster(e, "BROKER_PERSON_POD_ISSUER") }, []string{"BROKER_PERSON_POD_ISSUER", "BROKER_PERSON_ROSTER_GROUPS"}},
		{"the API server with no rosters", func(e map[string]string) { onlyCluster(e, "BROKER_PERSON_POD_API") }, []string{"BROKER_PERSON_POD_API", "BROKER_PERSON_ROSTER_GROUPS"}},
		{"the account with no rosters", func(e map[string]string) { onlyCluster(e, "BROKER_PERSON_POD_ACCOUNT") }, []string{"BROKER_PERSON_POD_ACCOUNT", "BROKER_PERSON_ROSTER_GROUPS"}},
		{"an issuer the broker does not hold", func(e map[string]string) { e["BROKER_PERSON_POD_ISSUER"] = "third" }, []string{"BROKER_PERSON_POD_ISSUER", `"third"`}},
		{"two issuers", func(e map[string]string) { e["BROKER_PERSON_POD_ISSUER"] = firstIssuer.Name + "," + secondIssuer.Name }, []string{"BROKER_PERSON_POD_ISSUER", "one issuer"}},
		{"an issuer name beside one bare issuer URL", func(e map[string]string) {
			e["BROKER_K8S_OIDC_ISSUER"] = secondIssuer.URL
		}, []string{"BROKER_PERSON_POD_ISSUER", "bare"}},
		{"an http API server", func(e map[string]string) { e["BROKER_PERSON_POD_API"] = "http://central.cluster.example" }, []string{"BROKER_PERSON_POD_API", "https"}},
		{"an API server URL with a path", func(e map[string]string) { e["BROKER_PERSON_POD_API"] = "https://central.cluster.example/api" }, []string{"BROKER_PERSON_POD_API", "no path"}},
		{"an account that is a person", func(e map[string]string) { e["BROKER_PERSON_POD_ACCOUNT"] = "ada@example.com" }, []string{"BROKER_PERSON_POD_ACCOUNT", "user-managed"}},
		{"a service agent", func(e map[string]string) {
			e["BROKER_PERSON_POD_ACCOUNT"] = "service-123@gcp-sa-container.iam.gserviceaccount.com"
		}, []string{"BROKER_PERSON_POD_ACCOUNT"}},
		{"an account a secret binds", func(e map[string]string) {
			e["BROKER_SERVICE_ACCOUNT_SECRETS"] = "CLUSTER_READER=pod-reader@example-project.iam.gserviceaccount.com"
		}, []string{"BROKER_PERSON_POD_ACCOUNT", "BROKER_SERVICE_ACCOUNT_SECRETS"}},
		{"a roster of the namespace trial", func(e map[string]string) {
			e["BROKER_PERSON_ROSTER_GROUPS"] = "engineering=engineering@example.com trial=trial@example.com"
		}, []string{"BROKER_PERSON_ROSTER_GROUPS", "trial"}},
		{"a roster entry not of the form", func(e map[string]string) { e["BROKER_PERSON_ROSTER_GROUPS"] = "engineering" }, []string{"BROKER_PERSON_ROSTER_GROUPS", "<namespace>=<group address>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := personPodsEnv()
			row.change(e)
			cfg, err := Load(env(e))
			if err == nil {
				t.Fatalf("Load(%s) loaded with rosters %v, want a refusal", row.name, cfg.PersonRosters)
			}
			for _, want := range row.says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(%s) = %q, want it to say %s", row.name, err, want)
				}
			}
		})
	}
}

func onlyCluster(e map[string]string, setting string) {
	for _, name := range []string{"BROKER_PERSON_ROSTER_GROUPS", "BROKER_PERSON_POD_ISSUER", "BROKER_PERSON_POD_API", "BROKER_PERSON_POD_ACCOUNT"} {
		if name != setting {
			delete(e, name)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestNoOtherSettingNamesThePersonLoginService(t *testing.T) {
	const account = "system:serviceaccount:engineering:robot"
	for _, tc := range []struct {
		setting, account string
		vm               bool
	}{
		{"BROKER_SERVICE_LOGINS", account, false},
		{"BROKER_SERVICES", account, false},
		{"BROKER_VM_SERVICES", exampleVMServiceAccount, true},
	} {
		for _, base := range []struct {
			name string
			env  func() map[string]string
		}{{"with person pods", personPodsEnv}, {"without person pods", namedIssuersEnv}} {
			load := func(service string) (Config, error) {
				e := base.env()
				if tc.vm {
					for _, name := range []string{"BROKER_GOOGLE_OIDC_AUDIENCE", "BROKER_VM_PROJECTS", "BROKER_VM_INSTANCES"} {
						e[name] = validVMEnv()[name]
					}
				}
				e[tc.setting] = service + "=" + tc.account
				return Load(env(e))
			}
			if _, err := load("example-other"); err != nil {
				t.Errorf("Load(%s=example-other=%s, %s) = %v, want it loaded, so that the refusal below is the name's", tc.setting, tc.account, base.name, err)
				continue
			}
			cfg, err := load("person")
			if err == nil {
				t.Errorf("Load(%s=person=%s, %s) = logins %v, services %v; want a refusal", tc.setting, tc.account, base.name, cfg.ServiceLogins, cfg.ServicesByAccount)
				continue
			}
			for _, want := range []string{tc.setting, `"person"`} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load(%s=person=%s, %s) = %q, want it to name %s", tc.setting, tc.account, base.name, err, want)
				}
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestThePersonDomainNeedsContainersOrPersonPods(t *testing.T) {
	e := namedIssuersEnv()
	e["BROKER_PERSON_DOMAIN"] = "example.com"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_PERSON_CONTAINERS") || !strings.Contains(err.Error(), "BROKER_PERSON_ROSTER_GROUPS") {
		t.Fatalf("Load(BROKER_PERSON_DOMAIN alone) = %v, want a refusal naming BROKER_PERSON_CONTAINERS and BROKER_PERSON_ROSTER_GROUPS", err)
	}
	if _, err := Load(env(personPodsEnv())); err != nil {
		t.Fatalf("Load(the person domain beside person pods, no containers) = %v, want it loaded", err)
	}
}
