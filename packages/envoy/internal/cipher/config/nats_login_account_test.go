package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

const hubsLogin = "system:serviceaccount:example-ns:example-login"

func TestTheHubsLoginGetsItsAccount(t *testing.T) {
	natsUser, natsIssuer, natsCurve, _ := natsSeeds(t)
	for _, row := range []struct {
		name    string
		env     map[string]string
		set     map[string]string
		issuers []string
	}{
		{"alone", withK8sIssuer(), map[string]string{natsLoginAccountSetting: " " + hubsLogin + "\n"}, []string{""}},
		{"with its issuer", namedIssuersEnv(), map[string]string{natsLoginAccountSetting: hubsLogin + "=" + secondIssuer.Name}, []string{secondIssuer.Name}},
		{"beside the two settings that name it too", withExchange(), map[string]string{
			natsLoginAccountSetting:        hubsLogin,
			"BROKER_EXCHANGE_JOB_ACCOUNTS": hubsLogin + "=EXAMPLE",
			"BROKER_NATS_URLS":             "nats://hub-a:4222",
			"BROKER_NATS_LEGION_PROJECTS":  "FIXTURE", "BROKER_NATS_LISTENER_MACHINE_IDS": "fixture-listener",
			"BROKER_NATS_SEED_FILE": natsUser, "BROKER_NATS_ISSUER_SEED_FILE": natsIssuer, "BROKER_NATS_XKEY_SEED_FILE": natsCurve,
			"BROKER_NATS_SERVICES":     "connection-cut/-/*=" + hubsLogin,
			"BROKER_NATS_SERVER_NAMES": "hub-0", "NATS_SERVICE_TOKEN_FILE": "/var/run/secrets/tokens/nats",
		}, []string{""}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for name, value := range row.set {
				row.env[name] = value
			}
			cfg, err := Load(env(row.env))
			if err != nil {
				t.Fatal(err)
			}
			want := api.NATSLoginAccount()
			want.Issuers = row.issuers
			account := identity.Account{Kind: kubernetes.Kind, Address: hubsLogin}
			if got := cfg.APIAccounts[account]; !reflect.DeepEqual(got, want) || cfg.NATSLoginAccount != account {
				t.Errorf("the login's account %v reads as %+v, want %+v", cfg.NATSLoginAccount, got, want)
			}
		})
	}
	if cfg, err := Load(env(withK8sIssuer())); err != nil || cfg.APIAccounts != nil || cfg.NATSLoginAccount != (identity.Account{}) {
		t.Errorf("without the setting Load reads the login's account %v among %v, %v; want none", cfg.NATSLoginAccount, cfg.APIAccounts, err)
	}
}

func TestTheHubsLoginsAccountIsRefused(t *testing.T) {
	if slices.Contains(api.KnownCallers(), api.NATSLoginAccount().Name) {
		t.Errorf("BROKER_API_ACCOUNTS offers the callers %q, want %s not among them", api.KnownCallers(), api.NATSLoginAccount().Name)
	}
	for _, row := range []struct {
		name string
		env  map[string]string
		set  map[string]string
		says []string
	}{
		{"by its name in BROKER_API_ACCOUNTS", withK8sIssuer(), map[string]string{"BROKER_API_ACCOUNTS": "nats-login=" + hubsLogin},
			[]string{"BROKER_API_ACCOUNTS", `"nats-login"`, "does not know"}},
		{"where BROKER_API_ACCOUNTS names it too", withK8sIssuer(), map[string]string{natsLoginAccountSetting: hubsLogin, "BROKER_API_ACCOUNTS": "listener=" + hubsLogin},
			[]string{natsLoginAccountSetting, "BROKER_API_ACCOUNTS", hubsLogin, `"listener"`}},
		{"beside a second one", withK8sIssuer(), map[string]string{natsLoginAccountSetting: hubsLogin + " " + ownDispatch},
			[]string{natsLoginAccountSetting, "BROKER_API_ACCOUNTS", "one account"}},
		{"in no form of an account", withK8sIssuer(), map[string]string{natsLoginAccountSetting: "example-login"},
			[]string{natsLoginAccountSetting, `"example-login"`}},
		{"with an issuer that has no name", namedIssuersEnv(), map[string]string{natsLoginAccountSetting: hubsLogin + "="},
			[]string{natsLoginAccountSetting, `"` + hubsLogin + `="`}},
		{"of an issuer that nobody lists", namedIssuersEnv(), map[string]string{natsLoginAccountSetting: hubsLogin + "=third"},
			[]string{natsLoginAccountSetting, `"third"`}},
		{"as a person's in BROKER_POD_OPERATORS", withK8sIssuer(), map[string]string{natsLoginAccountSetting: adaAccount,
			"BROKER_SERVICE_LOGINS": adaLoginService + "=" + adaAccount, "BROKER_POD_OPERATORS": adaPodOperator},
			[]string{"BROKER_POD_OPERATORS", natsLoginAccountSetting + " names it"}},
		{"as the one of persons' pods", personPodsEnv(), map[string]string{natsLoginAccountSetting: engineeringSessionAccount + "=" + secondIssuer.Name},
			[]string{"BROKER_PERSON_ROSTER_GROUPS", natsLoginAccountSetting + " names it"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for name, value := range row.set {
				row.env[name] = value
			}
			_, err := Load(env(row.env))
			if err == nil {
				t.Fatal("Load accepts it")
			}
			for _, want := range row.says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load refuses it with %q, want %s in it", err, want)
				}
			}
		})
	}
}
