import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from lib import *
G='packages/envoy/internal/cipher/config/'
edit(G+'nats_login.go',('''	return NATSLogin{NATS: nats, Identity:''','''	for _, service := range nats.platformServices() {
		if err := identities.Serves(service.Kind, identity.UseNATS, identity.Site{Setting: NATSServicesVariable, Entry: service.Name}); err != nil {
			return NATSLogin{}, err
		}
	}
	return NATSLogin{NATS: nats, Identity:'''))
edit(G+'BUILD.bazel',('        "nats_login_database_test.go",\n','        "nats_login_database_test.go",\n        "nats_login_test.go",\n'))
put(G+'nats_login_test.go','''package config

import (
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

func natsLoginEnv(t *testing.T) map[string]string {
	t.Helper()
	user, issuer, xkey, _ := natsSeeds(t)
	return map[string]string{
		"BROKER_K8S_OIDC_ISSUER":            "https://issuer.example",
		"BROKER_K8S_OIDC_AUDIENCE":          "broker",
		"BROKER_NATS_K8S_AUDIENCE":          "envoy-nats",
		"BROKER_NATS_URLS":                  "nats://hub-a:4222, nats://hub-b:4222",
		"BROKER_NATS_SEED_FILE":             user,
		"BROKER_NATS_ISSUER_SEED_FILE":      issuer,
		"BROKER_NATS_XKEY_SEED_FILE":        xkey,
		"BROKER_NATS_SERVICES":              "listener/dev-stack/*=system:serviceaccount:example-ns:example-listener",
		"BROKER_NATS_LEGION_PROJECTS":       "FIXTURE",
		"BROKER_NATS_LISTENER_MACHINE_IDS":  "dev-stack",
		"BROKER_NATS_STREAMS_OPERATOR_MADE": "true",
		"BROKER_NATS_PATH_POOL_SIZE":        "5",
		"BROKER_NATS_LOGIN_DATABASE_URL":    "postgres://login@database.example/login",
	}
}

func TestBothProgramsReadOneSetting(t *testing.T) {
	t.Parallel()
	today := natsLoginEnv(t)
	both := maps.Clone(today)
	both["BROKER_NATIVE_NATS_URLS"] = "nats://hub-c:4222"
	both["BROKER_NATS_SESSION_PROFILES"], both["BROKER_NATS_NATIVE_INSTALL"] = "legacy,native", "envoy 1.2 or later"
	cut := maps.Clone(today)
	cut["BROKER_NATS_SERVICES"] += " connection-cut/-/*=system:serviceaccount:example-ns:example-broker"
	cut["BROKER_NATS_SERVER_NAMES"], cut["NATS_SERVICE_TOKEN_FILE"] = "hub-0", "/var/run/secrets/tokens/nats"
	for name, login := range map[string]map[string]string{"today's servers alone": today, "both sets of servers": both, "with the cut": cut} {
		brokers := validEnv()
		maps.Copy(brokers, login)
		broker, err := Load(env(brokers))
		if err != nil {
			t.Fatalf("%s: the broker: %v", name, err)
		}
		program, err := LoadNATSLogin(env(login))
		if err != nil {
			t.Fatalf("%s: the login's own program: %v", name, err)
		}
		broker.NATS.HoldPoolSize, broker.NATS.HoldSigningKeys = 0, nil
		if !reflect.DeepEqual(broker.NATS, program.NATS) {
			t.Errorf("%s: the broker reads\\n%+v\\nand the login's own program\\n%+v", name, broker.NATS, program.NATS)
		}
		if alone := (identity.Shared{}); !reflect.DeepEqual(broker.Identity.WithShared(alone), program.Identity.WithShared(alone)) {
			t.Errorf("%s: the two programs read the platforms' settings differently", name)
		}
	}
}

func TestTheLoginsOwnProgramRefusesWhatItCannotDecideBy(t *testing.T) {
	t.Parallel()
	good := natsLoginEnv(t)
	for name, row := range map[string]struct{ setting, value, names string }{
		"no hub":                        {"BROKER_NATS_URLS", "", "BROKER_NATS_URLS"},
		"no database of the login's":    {"BROKER_NATS_LOGIN_DATABASE_URL", "", "BROKER_NATS_LOGIN_DATABASE_URL"},
		"the hold of writers":           {"BROKER_NATS_HOLD_READ", "true", "BROKER_NATS_HOLD_READ"},
		"a pool of none":                {"BROKER_NATS_PATH_POOL_SIZE", "0", "BROKER_NATS_PATH_POOL_SIZE"},
		"a switch of another form":      {"BROKER_NATS_STREAMS_OPERATOR_MADE", "yes", "BROKER_NATS_STREAMS_OPERATOR_MADE"},
		"a service that no key can prove": {"BROKER_NATS_K8S_AUDIENCE", "", "BROKER_NATS_K8S_AUDIENCE"},
	} {
		given := maps.Clone(good)
		given[row.setting] = row.value
		if _, err := LoadNATSLogin(env(given)); err == nil || !strings.Contains(err.Error(), row.names) {
			t.Errorf("%s: %v, want a refusal that names %s", name, err, row.names)
		}
	}
}
''')
