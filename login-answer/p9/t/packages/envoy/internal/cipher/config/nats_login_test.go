package config

import (
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/natsgrant"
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
			t.Errorf("%s: the broker reads\n%+v\nand the login's own program\n%+v", name, broker.NATS, program.NATS)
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
		"no hub":                          {"BROKER_NATS_URLS", "", "BROKER_NATS_URLS"},
		"no database of the login's":      {"BROKER_NATS_LOGIN_DATABASE_URL", "", "BROKER_NATS_LOGIN_DATABASE_URL"},
		"the hold of writers":             {"BROKER_NATS_HOLD_READ", "true", "BROKER_NATS_HOLD_READ"},
		"a pool of none":                  {"BROKER_NATS_PATH_POOL_SIZE", "0", "BROKER_NATS_PATH_POOL_SIZE"},
		"a switch of another form":        {"BROKER_NATS_STREAMS_OPERATOR_MADE", "yes", "BROKER_NATS_STREAMS_OPERATOR_MADE"},
		"a service that no key can prove": {"BROKER_NATS_K8S_AUDIENCE", "", "BROKER_NATS_K8S_AUDIENCE"},
		"the broker's address of itself":  {"BROKER_NATS_LOGIN_URL", "http://login.example:13391", "BROKER_NATS_LOGIN_URL"},
	} {
		given := maps.Clone(good)
		given[row.setting] = row.value
		if _, err := LoadNATSLogin(env(given)); err == nil || !strings.Contains(err.Error(), row.names) {
			t.Errorf("%s: %v, want a refusal that names %s", name, err, row.names)
		}
	}
}

func natsLoginAwayEnv(t *testing.T) map[string]string {
	t.Helper()
	given := validEnv()
	maps.Copy(given, natsLoginEnv(t))
	maps.Copy(given, map[string]string{
		"BROKER_NATS_SERVICES": given["BROKER_NATS_SERVICES"] +
			" connection-cut/-/*=system:serviceaccount:example-ns:example-broker" +
			" wake-advisories/-/*=system:serviceaccount:example-ns:example-advisories",
		"BROKER_NATS_SERVER_NAMES":     "hub-0, hub-1",
		"BROKER_NATS_WAKE_READERS":     natsgrant.SessionWatchDurable,
		"NATS_SERVICE_TOKEN_FILE":      "/var/run/secrets/tokens/nats",
		"BROKER_NATIVE_NATS_URLS":      "nats://hub-c:4222",
		"BROKER_NATS_SESSION_PROFILES": "legacy,native",
		"BROKER_NATS_NATIVE_INSTALL":   "envoy 1.2 or later",
		"BROKER_NATS_LOGIN_URL":        "http://login.example:13391/",
		"BROKER_NATS_LOGIN_TOKEN_FILE": "/var/run/secrets/login/token",
		"BROKER_NATS_LOGIN_PUBLIC_URL": "https://login.example",
	})
	return given
}

func TestABrokerThatLeavesTheHubToAProgramKeepsWhatItStillNeeds(t *testing.T) {
	t.Parallel()
	whole := natsLoginAwayEnv(t)
	without := func(settings ...string) map[string]string {
		given := maps.Clone(whole)
		for _, setting := range settings {
			delete(given, setting)
		}
		return given
	}
	if _, err := Load(env(without("BROKER_NATS_LOGIN_URL", "BROKER_NATS_LOGIN_TOKEN_FILE", "BROKER_NATS_LOGIN_PUBLIC_URL"))); err != nil {
		t.Fatalf("the day before the switch: %v", err)
	}
	keys := []string{"BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE"}
	answers := append([]string{
		"BROKER_NATS_LEGION_PROJECTS", "BROKER_NATS_LISTENER_MACHINE_IDS", "BROKER_NATS_WAKE_READERS", "NATS_SERVICE_TOKEN_FILE",
		"BROKER_NATS_SESSION_PROFILES", "BROKER_NATIVE_NATS_URLS",
	}, keys...)
	hub := []string{"nats://hub-a:4222", "nats://hub-b:4222"}
	for name, row := range map[string]struct {
		given   map[string]string
		urls    []string
		install string
	}{
		"on the day of the switch":      {whole, hub, "envoy 1.2 or later"},
		"once the keys have left":       {without(keys...), hub, "envoy 1.2 or later"},
		"with no setting of an answer":  {without(answers...), hub, "envoy 1.2 or later"},
		"on a hub that it never signed": {without(append([]string{"BROKER_NATS_URLS", "BROKER_NATS_NATIVE_INSTALL"}, answers...)...), nil, ""},
	} {
		identities, err := boot.Load(env(row.given))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		program, err := loadNATSLoginProgram(env(row.given))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		services, err := ParseNATSServices(row.given["BROKER_NATS_SERVICES"], identities)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := loadNATSLoginAway(env(row.given), identities, program)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := NATSCallout{
			URLs: row.urls, Services: services, ServerNames: []string{"hub-0", "hub-1"}, SessionPaths: NATSSessionPaths{Install: row.install},
			LoginProgram: NATSLoginProgram{URL: "http://login.example:13391", TokenFile: "/var/run/secrets/login/token", PublicURL: "https://login.example"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the broker reads\n%+v\nwant\n%+v", name, got, want)
		}
		if checked := got.platformServices(); len(checked) != len(services) {
			t.Errorf("%s: the broker checks the platforms of %d of its %d services", name, len(checked), len(services))
		}
	}
}

func TestABrokerRefusesAProgramThatCannotAnswerForIt(t *testing.T) {
	t.Parallel()
	const address, token, public = "BROKER_NATS_LOGIN_URL", "BROKER_NATS_LOGIN_TOKEN_FILE", "BROKER_NATS_LOGIN_PUBLIC_URL"
	for name, row := range map[string]struct {
		changes map[string]string
		names   string
	}{
		"a release that cannot switch yet": {nil, "cannot leave the NATS hub to another program yet"},
		"no token for it":                  {map[string]string{token: ""}, token},
		"no address for operators":         {map[string]string{public: ""}, public},
		"a token alone":                    {map[string]string{address: "", public: ""}, token},
		"an address for operators alone":   {map[string]string{address: "", token: ""}, public},
		"no scheme":                        {map[string]string{address: "login.example:13391"}, address},
		"a path":                           {map[string]string{address: "http://login.example/v1"}, address},
		"a query":                          {map[string]string{address: "http://login.example?copy=1"}, address},
		"a credential":                     {map[string]string{address: "http://broker:hunter2@login.example"}, address},
		"operators without TLS":            {map[string]string{public: "http://login.example"}, public},
		"a path for operators":             {map[string]string{public: "https://login.example/hub"}, public},
		"the hold of writers":              {map[string]string{"BROKER_NATS_HOLD_READ": "true"}, "BROKER_NATS_HOLD_READ"},
		"an entry of no service":           {map[string]string{"BROKER_NATS_SERVICES": "nobody"}, "BROKER_NATS_SERVICES"},
		"a cut that names no server":       {map[string]string{"BROKER_NATS_SERVER_NAMES": ""}, "BROKER_NATS_SERVER_NAMES"},
		"two lines of an install":          {map[string]string{"BROKER_NATS_NATIVE_INSTALL": "envoy 1.2\nor later"}, "BROKER_NATS_NATIVE_INSTALL"},
		"a credential for the wake lane":   {map[string]string{"BROKER_NATS_URLS": "nats://broker:hunter2@hub-a:4222"}, "BROKER_NATS_URLS"},
		"no keys, and no program either":   {map[string]string{address: "", token: "", public: "", "BROKER_NATS_SEED_FILE": ""}, "BROKER_NATS_SEED_FILE"},
	} {
		given := natsLoginAwayEnv(t)
		maps.Copy(given, row.changes)
		_, err := Load(env(given))
		if err == nil || !strings.Contains(err.Error(), row.names) {
			t.Errorf("%s: %v, want a refusal that names %s", name, err, row.names)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the refusal prints the credential: %v", name, err)
		}
	}
}
