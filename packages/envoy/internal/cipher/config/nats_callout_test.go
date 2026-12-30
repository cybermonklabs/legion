package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func natsSeeds(t *testing.T) (user, account, curve string, seeds []string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, create func() (nkeys.KeyPair, error)) string {
		pair, err := create()
		if err != nil {
			t.Fatal(err)
		}
		seed, err := pair.Seed()
		if err != nil {
			t.Fatal(err)
		}
		seeds = append(seeds, string(seed))
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, append(seed, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	return write("user.seed", nkeys.CreateUser), write("issuer.seed", nkeys.CreateAccount), write("xkey.seed", nkeys.CreateCurveKeys), seeds
}

func entryTexts(services []NATSService) string {
	texts := make([]string, len(services))
	for index, entry := range services {
		texts[index] = entry.Text
	}
	return strings.Join(texts, " ")
}

// If this test fails because it is brittle, delete it.
func TestNATSCalloutSettings(t *testing.T) {
	user, account, curve, seeds := natsSeeds(t)
	full := func() map[string]string {
		e := validEnv()
		e["BROKER_NATS_URLS"] = "nats://hub-a:4222, nats://hub-b:4222"
		e["BROKER_NATS_SEED_FILE"] = user
		e["BROKER_NATS_ISSUER_SEED_FILE"] = account
		e["BROKER_NATS_XKEY_SEED_FILE"] = curve
		e["BROKER_NATS_SERVICES"] = "listener/dev-stack/*=system:serviceaccount:example-ns:example-listener"
		e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "dev-stack edge-a"
		return e
	}

	t.Run("none set is no service", func(t *testing.T) {
		cfg, err := Load(env(validEnv()))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.NATS.Enabled() || len(cfg.NATS.URLs) != 0 || cfg.NATS.SeedFile != "" {
			t.Fatalf("an environment naming no NATS setting configured %+v", cfg.NATS)
		}
	})
	t.Run("every setting", func(t *testing.T) {
		e := full()
		e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "https://issuer.example", "broker"
		e["BROKER_NATS_K8S_AUDIENCE"] = "envoy-nats"
		e["BROKER_NATS_GOOGLE_AUDIENCE"] = "envoy-nats-google"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		want := NATSCallout{
			URLs: []string{"nats://hub-a:4222", "nats://hub-b:4222"}, SeedFile: user, IssuerSeedFile: account, XKeySeedFile: curve,
			Account: GlobalNATSAccount,
		}
		if pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind); pods.NATSAudience != "envoy-nats" {
			t.Errorf("the pod provider's NATS audience = %q, want envoy-nats", pods.NATSAudience)
		}
		if machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind); machines.NATSAudience != "envoy-nats-google" {
			t.Errorf("the google provider's NATS audience = %q, want envoy-nats-google", machines.NATSAudience)
		}
		if !cfg.NATS.Enabled() || strings.Join(cfg.NATS.URLs, " ") != strings.Join(want.URLs, " ") ||
			cfg.NATS.SeedFile != want.SeedFile || cfg.NATS.IssuerSeedFile != want.IssuerSeedFile || cfg.NATS.XKeySeedFile != want.XKeySeedFile ||
			entryTexts(cfg.NATS.Services) != e["BROKER_NATS_SERVICES"] || cfg.NATS.Account != want.Account {
			t.Fatalf("read %+v, want %+v with the services %s", cfg.NATS, want, e["BROKER_NATS_SERVICES"])
		}
	})
	longest := strings.Repeat("e", 64)
	for raw, want := range map[string]string{"$G": GlobalNATSAccount, "ENVOY": "ENVOY", " ENVOY ": "ENVOY", "envoy_clients-2": "envoy_clients-2", longest: longest} {
		t.Run("the account "+strconv.Quote(raw), func(t *testing.T) {
			e := full()
			e[NATSAccountVariable] = raw
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.NATS.Account != want {
				t.Fatalf("%s %q read as account %q, want %q", NATSAccountVariable, raw, cfg.NATS.Account, want)
			}
		})
	}
	t.Run("only edge-listener services is no service", func(t *testing.T) {
		e := validEnv()
		e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "https://issuer.example", "broker"
		e["BROKER_NATS_SERVICES"] = "edge-listener/edge-a/PRIV=system:serviceaccount:example-ns:example-edge-listener"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.NATS.Enabled() || entryTexts(cfg.NATS.Services) != e["BROKER_NATS_SERVICES"] || len(cfg.NATS.URLs) != 0 || cfg.NATS.SeedFile != "" {
			t.Fatalf("an environment naming only edge-listener services configured %+v, want them read and no service", cfg.NATS)
		}
	})
	t.Run("a Kubernetes edge listener beside named cluster issuers", func(t *testing.T) {
		e := namedIssuersEnv()
		e["BROKER_NATS_SERVICES"] = "edge-listener/edge-a/PRIV=system:serviceaccount:example-ns:example-edge-listener=" + secondIssuer.Name
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		if edges := cfg.NATS.EdgeListeners(); len(edges) != 1 || !slices.Equal(edges[0].Issuers, []string{secondIssuer.Name}) {
			t.Fatalf("an edge listener naming the issuer %s read as %+v, want that issuer alone", secondIssuer.Name, edges)
		}
	})
	t.Run("a Google edge listener is the audience's Google caller", func(t *testing.T) {
		e := validEnv()
		e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "https://broker.example/machines"
		e["BROKER_NATS_SERVICES"] = "edge-listener/edge-g/PRIV=google:example-edge@example-project.iam.gserviceaccount.com"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
		if machines.Audience != e["BROKER_GOOGLE_OIDC_AUDIENCE"] || entryTexts(cfg.NATS.Services) != e["BROKER_NATS_SERVICES"] || cfg.NATS.Enabled() {
			t.Fatalf("a Google edge listener with its audience configured audience %q and %+v", machines.Audience, cfg.NATS)
		}
	})
	for name, row := range map[string]struct {
		edit  map[string]string
		names string
	}{
		"a Google edge listener with no Google audience": {map[string]string{
			"BROKER_NATS_SERVICES": "edge-listener/edge-g/PRIV=google:example-edge@example-project.iam.gserviceaccount.com",
		}, "BROKER_GOOGLE_OIDC_AUDIENCE"},
		"a Kubernetes edge listener with no cluster issuer": {map[string]string{
			"BROKER_NATS_SERVICES": "edge-listener/edge-a/PRIV=system:serviceaccount:example-ns:example-edge-listener",
		}, "BROKER_K8S_OIDC_ISSUER"},
	} {
		t.Run(name, func(t *testing.T) {
			e := validEnv()
			for key, value := range row.edit {
				e[key] = value
			}
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), row.names) || !strings.Contains(err.Error(), "edge-listener") {
				t.Fatalf("want a refusal naming %s and the edge-listener entry, got %v", row.names, err)
			}
		})
	}
	for name, row := range map[string]struct {
		env   func() map[string]string
		entry string
	}{
		"an edge listener's entry with no account, and no cluster issuer": {validEnv, "edge-listener/edge-a/PRIV"},
		"a listener's entry with no account, beside the auth service":     {full, "listener/dev-stack/*"},
		"an edge listener's entry with two machine ids":                   {validEnv, "edge-listener/edge-a/edge-b/PRIV=system:serviceaccount:example-ns:example-edge-listener"},
	} {
		t.Run(name, func(t *testing.T) {
			e := row.env()
			e["BROKER_NATS_SERVICES"] = row.entry
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), "BROKER_NATS_SERVICES must be <kind>/") || !strings.Contains(err.Error(), strconv.Quote(row.entry)) {
				t.Fatalf("want the entry form's refusal quoting %q, got %v", row.entry, err)
			}
			if strings.Contains(err.Error(), "BROKER_K8S_OIDC_ISSUER") {
				t.Fatalf("the refusal of an entry that names no account asks for the cluster issuer: %v", err)
			}
		})
	}

	refusals := []struct {
		name  string
		edit  func(map[string]string)
		names string
	}{
		{"a broker wake with a machine id", func(e map[string]string) {
			e[NATSServicesVariable] = "broker-wake/host-a/*=system:serviceaccount:example-ns:broker"
		}, NATSServicesVariable},
		{"no URLs", func(e map[string]string) { delete(e, "BROKER_NATS_URLS") }, "BROKER_NATS_URLS"},
		{"no seed file", func(e map[string]string) { delete(e, "BROKER_NATS_SEED_FILE") }, "BROKER_NATS_SEED_FILE"},
		{"no issuer seed file", func(e map[string]string) { delete(e, "BROKER_NATS_ISSUER_SEED_FILE") }, "BROKER_NATS_ISSUER_SEED_FILE"},
		{"no xkey seed file", func(e map[string]string) { delete(e, "BROKER_NATS_XKEY_SEED_FILE") }, "BROKER_NATS_XKEY_SEED_FILE"},
		{"only the services", func(e map[string]string) {
			for _, name := range []string{"BROKER_NATS_URLS", "BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE"} {
				delete(e, name)
			}
		}, "BROKER_NATS_URLS"},
		{"only the services, an edge listener among them", func(e map[string]string) {
			for _, name := range []string{"BROKER_NATS_URLS", "BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE"} {
				delete(e, name)
			}
			e["BROKER_NATS_SERVICES"] = "edge-listener/edge-a/PRIV=system:serviceaccount:example-ns:example-edge-listener " + e["BROKER_NATS_SERVICES"]
		}, "BROKER_NATS_URLS"},
		{"edge-listener services and a seed file", func(e map[string]string) {
			for _, name := range []string{"BROKER_NATS_URLS", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE"} {
				delete(e, name)
			}
			e["BROKER_NATS_SERVICES"] = "edge-listener/edge-a/PRIV=system:serviceaccount:example-ns:example-edge-listener"
		}, "BROKER_NATS_URLS"},
		{"a user seed in the issuer file", func(e map[string]string) { e["BROKER_NATS_ISSUER_SEED_FILE"] = user }, "BROKER_NATS_ISSUER_SEED_FILE"},
		{"a user seed in the xkey file", func(e map[string]string) { e["BROKER_NATS_XKEY_SEED_FILE"] = user }, "BROKER_NATS_XKEY_SEED_FILE"},
		{"an account seed in the seed file", func(e map[string]string) { e["BROKER_NATS_SEED_FILE"] = account }, "BROKER_NATS_SEED_FILE"},
		{"a seed file that is not there", func(e map[string]string) { e["BROKER_NATS_SEED_FILE"] = user + ".missing" }, "BROKER_NATS_SEED_FILE"},
		{"a Kubernetes audience with no Kubernetes issuer", func(e map[string]string) { e["BROKER_NATS_K8S_AUDIENCE"] = "envoy-nats" }, "BROKER_K8S_OIDC_ISSUER"},
		{"the shared Envoy bearer", func(e map[string]string) { e["BROKER_ENVOY_TOKEN"] = "shared" }, "BROKER_ENVOY_ACCOUNT_TOKEN_FILE"},
		{"the shared Envoy bearer's file", func(e map[string]string) { e["BROKER_ENVOY_TOKEN_FILE"] = "/run/token" }, "BROKER_ENVOY_ACCOUNT_TOKEN_FILE"},
		{"an Envoy URL with no account token", func(e map[string]string) { e["BROKER_ENVOY_URL"] = "https://listener.example" }, "BROKER_ENVOY_ACCOUNT_TOKEN_FILE"},
		{"a wake lane with no token to publish on it", func(e map[string]string) { e["BROKER_ENVOY_WAKE_LANE"] = "brokerwake" }, "BROKER_ENVOY_WAKE_TOKEN_FILE"},
		{"a wake lane that is no lane of the broker's", func(e map[string]string) {
			e["BROKER_ENVOY_WAKE_LANE"], e["BROKER_ENVOY_WAKE_TOKEN_FILE"] = "true", "/run/wake-token"
		}, "BROKER_ENVOY_WAKE_LANE must be brokerwake"},
		{"only the account", func(e map[string]string) {
			for _, name := range []string{"BROKER_NATS_URLS", "BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE", "BROKER_NATS_SERVICES"} {
				delete(e, name)
			}
			e[NATSAccountVariable] = "ENVOY"
		}, "BROKER_NATS_URLS"},
	}
	for _, row := range refusals {
		t.Run(row.name, func(t *testing.T) {
			e := full()
			row.edit(e)
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), row.names) {
				t.Fatalf("want a refusal naming %s, got %v", row.names, err)
			}
			for _, seed := range seeds {
				if strings.Contains(err.Error(), seed) {
					t.Fatalf("the refusal prints a seed: %v", err)
				}
			}
		})
	}
	password := rand.Text()
	seed := seeds[0]
	accountRefusals := map[string]string{
		"an account of two tokens":                     "a.b",
		"an account with a space":                      "ENVOY X",
		"an account that is a wildcard":                ">",
		"the system account":                           "$SYS",
		"an account past 64 characters":                longest + "e",
		"an account that is an nkey seed":              seed,
		"an account that is a lower-case nkey seed":    strings.ToLower(seed),
		"an account that is a prefixed nkey seed":      "acct_" + seed,
		"an account that is an nkey seed split by '-'": seed[:29] + "-" + seed[29:],
		"an account that is a URL":                     (&url.URL{Scheme: "nats", User: url.UserPassword("svc", password), Host: "hub-b:4222"}).String(),
	}
	for name, raw := range accountRefusals {
		t.Run(name, func(t *testing.T) {
			e := full()
			e[NATSAccountVariable] = raw
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), NATSAccountVariable) {
				t.Fatalf("want a refusal naming %s, got %v", NATSAccountVariable, err)
			}
			if strings.Contains(err.Error(), raw) {
				t.Fatalf("the refusal prints the value it refused: %v", err)
			}
		})
	}
	t.Run("the kinds that have changed over", func(t *testing.T) {
		e := full()
		cfg, err := Load(env(e))
		if err != nil || cfg.NATS.OwnAccountKinds.String() != "" {
			t.Fatalf("a setting that is not set reads as %q, %v", cfg.NATS.OwnAccountKinds, err)
		}
		for value, want := range map[string]string{"": "", "  ": "", "session daemon": "session daemon", "  session   daemon ": "session daemon"} {
			e["BROKER_NATS_OWN_ACCOUNT_KINDS"] = value
			if cfg, err = Load(env(e)); err != nil {
				t.Fatal(err)
			}
			setting := cfg.NATS.OwnAccountKinds
			got := setting.At(time.Now())
			if setting.String() != want || got.Has("session") != (want != "") || got.Has("daemon") != (want != "") || got.Has("listener") {
				t.Fatalf("%q reads as %q", value, setting)
			}
		}
	})
	senders := []string{"listener", "webhook-listener", "edge-listener", "dispatch"}
	starts := []string{"daemon", "session daemon", "session " + strings.Join(senders, " "), "session daemon " + strings.Join(senders, " "), "jsread", "jsread topology", "topology daemon jsread",
		"daemon@2027-01-20T12:00:00Z", "daemon@until:2027-01-20T12:00:00Z", "daemon@2020-01-20T12:00:00Z session",
		"session dispatch@2027-01-20T12:00:00Z listener@until:2027-01-20T12:00:05Z",
		"topology@2027-01-20T12:00:00Z jsread@2027-01-20T12:00:00Z", "topology@2027-01-20T12:00:05Z jsread@2027-01-20T12:00:00Z",
		"jsread@until:2027-01-20T12:00:05Z topology@until:2027-01-20T12:00:00Z", "jsread topology@until:2027-01-20T12:00:00Z"}
	refused := map[string]struct{ value, names string }{
		"a word that is no kind":    {"session sessions", `"sessions"`},
		"a comma between two words": {"session,daemon", `"session,daemon"`},
		"topology alone":            {"topology", "topology without jsread"},
		"topology and the sessions": {"session topology", "topology without jsread"},

		"a moment with a part of a second":         {"session daemon@2027-01-20T12:00:00.5Z", `"daemon@2027-01-20T12:00:00.5Z"`},
		"a moment with a part that is zero":        {"daemon@2027-01-20T12:00:00.000Z", `"daemon@2027-01-20T12:00:00.000Z"`},
		"a moment in another zone":                 {"daemon@2027-01-20T13:00:00+01:00", `"daemon@2027-01-20T13:00:00+01:00"`},
		"a moment that names UTC as an offset":     {"daemon@2027-01-20T12:00:00+00:00", `"daemon@2027-01-20T12:00:00+00:00"`},
		"a moment without a zone":                  {"daemon@2027-01-20T12:00:00", `"daemon@2027-01-20T12:00:00"`},
		"a moment that is a day":                   {"daemon@2027-01-20", `"daemon@2027-01-20"`},
		"a day that no month has":                  {"daemon@2027-02-30T12:00:00Z", `"daemon@2027-02-30T12:00:00Z"`},
		"an empty moment":                          {"daemon@", `"daemon@"`},
		"an empty moment of the way back":          {"daemon@until:", `"daemon@until:"`},
		"another word before a moment":             {"daemon@from:2027-01-20T12:00:00Z", `"daemon@from:2027-01-20T12:00:00Z"`},
		"a moment of the sessions":                 {"session@2027-01-20T12:00:00Z", `"session@2027-01-20T12:00:00Z", and session takes no moment`},
		"a moment of the way back of the sessions": {"session@until:2027-01-20T12:00:00Z", `"session@until:2027-01-20T12:00:00Z", and session takes no moment`},
		"a moment of a word that is no kind":       {"sessions@2027-01-20T12:00:00Z", `"sessions@2027-01-20T12:00:00Z", which is no kind`},
		"a kind twice":                             {"daemon session daemon", "daemon twice"},
		"a kind with a moment and without":         {"daemon daemon@2027-01-20T12:00:00Z", "daemon twice"},
		"a kind with a moment there and one back":  {"daemon@2027-01-20T12:00:00Z daemon@until:2027-01-21T12:00:00Z", "daemon twice"},

		"topology five seconds before the readers": {"jsread@2027-01-20T12:00:05Z topology@2027-01-20T12:00:00Z",
			"from 2027-01-20T12:00:00Z on, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
		"topology before the moment of the readers": {"jsread@2027-01-20T12:00:05Z topology",
			"before 2027-01-20T12:00:05Z, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
		"the readers back five seconds before topology": {"jsread@until:2027-01-20T12:00:00Z topology@until:2027-01-20T12:00:05Z",
			"from 2027-01-20T12:00:00Z on, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
		"the readers back and topology not": {"topology jsread@until:2027-01-20T12:00:00Z",
			"from 2027-01-20T12:00:00Z on, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
		"topology after a passed moment of the readers": {"jsread@2020-01-20T12:00:00Z topology",
			"before 2020-01-20T12:00:00Z, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
	}
	for _, sender := range senders {
		starts = append(starts, "session "+sender, sender+" daemon session")
		refused[sender+" alone"] = struct{ value, names string }{sender, sender + " without session"}
		refused[sender+" and the daemons"] = struct{ value, names string }{"daemon " + sender, sender + " without session"}
		refused[sender+" alone from a moment on"] = struct{ value, names string }{sender + "@2027-01-20T12:00:00Z",
			"from 2027-01-20T12:00:00Z on, BROKER_NATS_OWN_ACCOUNT_KINDS names " + sender + " without session"}
		refused[sender+" alone until a moment"] = struct{ value, names string }{sender + "@until:2027-01-20T12:00:00Z",
			"before 2027-01-20T12:00:00Z, BROKER_NATS_OWN_ACCOUNT_KINDS names " + sender + " without session"}
	}
	for _, value := range starts {
		t.Run("changed kinds "+value, func(t *testing.T) {
			e := full()
			e["BROKER_NATS_OWN_ACCOUNT_KINDS"] = value
			cfg, err := Load(env(e))
			if err != nil || cfg.NATS.OwnAccountKinds.String() != value {
				t.Fatalf("%s reads as %q, %v", value, cfg.NATS.OwnAccountKinds, err)
			}
		})
	}
	for name, row := range refused {
		t.Run("changed kinds with "+name, func(t *testing.T) {
			e := full()
			e["BROKER_NATS_OWN_ACCOUNT_KINDS"] = row.value
			if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_NATS_OWN_ACCOUNT_KINDS") || !strings.Contains(err.Error(), row.names) {
				t.Fatalf("want a refusal of BROKER_NATS_OWN_ACCOUNT_KINDS that names %s, got %v", row.names, err)
			}
		})
	}
	secret := rand.Text()
	userAndPassword := (&url.URL{Scheme: "nats", User: url.UserPassword("svc", secret), Host: "hub-b:4222"}).String()
	for _, row := range []struct{ name, urls, names string }{
		{"a user and password", "nats://hub-a:4222, " + userAndPassword, "BROKER_NATS_URLS entry 2"},
		{"a token as the user", (&url.URL{Scheme: "nats", User: url.User(secret), Host: "hub-a:4222"}).String(), "BROKER_NATS_URLS entry 1"},
		{"user info with no scheme", strings.TrimPrefix(userAndPassword, "nats://"), "BROKER_NATS_URLS entry 1"},
		{"no URL at all", strings.Replace(userAndPassword, secret, secret+"%zz", 1), "BROKER_NATS_URLS entry 1"},
		{"a token holding a / as the user", "nats://hub-a:4222, nats://" + secret + "/rest@hub-b:4222", "BROKER_NATS_URLS entry 2 carries user info"},
		{"a token in its query", "nats://hub-a:4222?token=" + secret, "BROKER_NATS_URLS entry 1 carries a query or a fragment"},
		{"a token in its fragment", "nats://hub-a:4222#" + secret, "BROKER_NATS_URLS entry 1 carries a query or a fragment"},
	} {
		t.Run("a hub URL with "+row.name, func(t *testing.T) {
			e := full()
			e["BROKER_NATS_URLS"] = row.urls
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), row.names) {
				t.Fatalf("want a refusal naming %s, got %v", row.names, err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("the refusal prints the URL's user info: %v", err)
			}
		})
	}
	t.Run("an Envoy URL and its account token file", func(t *testing.T) {
		e := validEnv()
		e["BROKER_ENVOY_URL"] = "https://listener.example"
		e["BROKER_ENVOY_ACCOUNT_TOKEN_FILE"] = "/var/run/secrets/tokens/envoy"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.EnvoyAccountTokenFile != "/var/run/secrets/tokens/envoy" {
			t.Fatalf("read %q", cfg.EnvoyAccountTokenFile)
		}
	})
	for _, row := range []struct {
		name, lane string
		onLane     bool
	}{
		{"a wake lane and its token file", "brokerwake", true},
		{"a wake token file whose lane was cleared", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := full()
			e["BROKER_ENVOY_WAKE_LANE"], e["BROKER_ENVOY_WAKE_TOKEN_FILE"] = row.lane, "/run/wake-token"
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.EnvoyWakeOnLane != row.onLane || cfg.EnvoyWakeTokenFile != "/run/wake-token" {
				t.Fatalf("read on lane %t with token file %q; want %t with /run/wake-token", cfg.EnvoyWakeOnLane, cfg.EnvoyWakeTokenFile, row.onLane)
			}
		})
	}
	t.Run("a wake token file with no hub", func(t *testing.T) {
		e := validEnv()
		e["BROKER_ENVOY_WAKE_TOKEN_FILE"] = "/run/wake-token"
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_NATS_URLS") {
			t.Fatalf("Load = %v; want the missing BROKER_NATS_URLS named", err)
		}
	})
}

func holdKey(t *testing.T) (ed25519.PublicKey, string) {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return public, base64.RawURLEncoding.EncodeToString(public)
}

// If this test fails because it is brittle, delete it.
func TestNATSHoldSettings(t *testing.T) {
	first, firstText := holdKey(t)
	second, secondText := holdKey(t)
	third, thirdText := holdKey(t)

	t.Run("unset", func(t *testing.T) {
		cfg, err := Load(env(validEnv()))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.NATS.HoldRead || cfg.NATS.HoldSigningKeys != nil || cfg.NATS.HoldPoolSize != 2 || cfg.NATS.PathPoolSize != 8 {
			t.Fatalf("an environment naming no hold setting read HoldRead %v, %d keys, pools %d and %d; want false, none, 2 and 8",
				cfg.NATS.HoldRead, len(cfg.NATS.HoldSigningKeys), cfg.NATS.HoldPoolSize, cfg.NATS.PathPoolSize)
		}
	})
	t.Run("every setting", func(t *testing.T) {
		e := validEnv()
		e["BROKER_NATS_HOLD_READ"] = "true"
		e["BROKER_NATS_HOLD_SIGNING_KEYS"] = " " + firstText + ",\n" + secondText + " ,, " + thirdText + "\t"
		e["BROKER_NATS_HOLD_POOL_SIZE"], e["BROKER_NATS_PATH_POOL_SIZE"] = "64", "63"
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.NATS.HoldRead || cfg.NATS.HoldPoolSize != 64 || cfg.NATS.PathPoolSize != 63 {
			t.Fatalf("read HoldRead %v and pools %d and %d, want true, 64 and 63", cfg.NATS.HoldRead, cfg.NATS.HoldPoolSize, cfg.NATS.PathPoolSize)
		}
		want := []ed25519.PublicKey{first, second, third}
		if len(cfg.NATS.HoldSigningKeys) != len(want) {
			t.Fatalf("read %d keys, want %d", len(cfg.NATS.HoldSigningKeys), len(want))
		}
		for i, key := range want {
			if !key.Equal(cfg.NATS.HoldSigningKeys[i]) {
				t.Fatalf("key %d is not the key the list names in that place", i+1)
			}
		}
		e["BROKER_NATS_HOLD_READ"] = "false"
		if cfg, err = Load(env(e)); err != nil || cfg.NATS.HoldRead {
			t.Fatalf("BROKER_NATS_HOLD_READ=false read HoldRead %v, %v; want false", cfg.NATS.HoldRead, err)
		}
	})

	padded := base64.URLEncoding.EncodeToString(first)
	short := base64.RawURLEncoding.EncodeToString(first[:31])
	standard := base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat("\xff", ed25519.PublicKeySize)))
	for _, row := range []struct {
		name, setting, value, names string
		hidden                      []string
	}{
		{"a switch that is neither true nor false", "BROKER_NATS_HOLD_READ", "yes", "BROKER_NATS_HOLD_READ", nil},
		{"a key that is no base64url", "BROKER_NATS_HOLD_SIGNING_KEYS", firstText + " not*a*key", "BROKER_NATS_HOLD_SIGNING_KEYS entry 2", []string{"not*a*key"}},
		{"a padded key", "BROKER_NATS_HOLD_SIGNING_KEYS", padded, "BROKER_NATS_HOLD_SIGNING_KEYS entry 1", []string{padded}},
		{"a key of 31 bytes", "BROKER_NATS_HOLD_SIGNING_KEYS", secondText + "," + short, "BROKER_NATS_HOLD_SIGNING_KEYS entry 2", []string{short}},
		{"a key in standard base64", "BROKER_NATS_HOLD_SIGNING_KEYS", standard, "BROKER_NATS_HOLD_SIGNING_KEYS entry 1", []string{standard}},
		{"a pool of none", "BROKER_NATS_HOLD_POOL_SIZE", "0", "BROKER_NATS_HOLD_POOL_SIZE", nil},
		{"a pool above the most", "BROKER_NATS_HOLD_POOL_SIZE", "65", "BROKER_NATS_HOLD_POOL_SIZE", nil},
		{"a pool that is no number", "BROKER_NATS_HOLD_POOL_SIZE", "two", "BROKER_NATS_HOLD_POOL_SIZE", nil},
		{"a paths' pool of none", "BROKER_NATS_PATH_POOL_SIZE", "0", "BROKER_NATS_PATH_POOL_SIZE", nil},
		{"a paths' pool above the most", "BROKER_NATS_PATH_POOL_SIZE", "65", "BROKER_NATS_PATH_POOL_SIZE", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := validEnv()
			e[row.setting] = row.value
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), row.names) {
				t.Fatalf("want a refusal naming %s, got %v", row.names, err)
			}
			for _, text := range row.hidden {
				if strings.Contains(err.Error(), text) {
					t.Fatalf("the refusal prints the entry's text %q: %v", text, err)
				}
			}
		})
	}
}

func TestProtectedConsumerConfigReadsBothLists(t *testing.T) {
	user, account, curve, seeds := natsSeeds(t)
	full := func() map[string]string {
		e := validEnv()
		e["BROKER_NATS_URLS"] = "nats://hub.example:4222"
		e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = user, account, curve
		e["BROKER_NATS_LEGION_PROJECTS"] = "INFRA AB2"
		e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "other-machine example-machine"
		return e
	}
	for _, variable := range []string{"BROKER_NATS_LEGION_PROJECTS", "BROKER_NATS_LISTENER_MACHINE_IDS"} {
		t.Run("absent "+variable, func(t *testing.T) {
			e := full()
			delete(e, variable)
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), variable) {
				t.Fatalf("want a refusal naming %s, got %v", variable, err)
			}
		})
	}
	for _, separator := range []string{" ", ",", " ,\t\n"} {
		t.Run("lists separated by "+strconv.Quote(separator), func(t *testing.T) {
			e := full()
			e["BROKER_NATS_LEGION_PROJECTS"] = strings.Join([]string{"INFRA", "AB2"}, separator)
			e["BROKER_NATS_LISTENER_MACHINE_IDS"] = strings.Join([]string{"other-machine", "example-machine"}, separator)
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.NATS.Protected == nil {
				t.Fatal("the auth service has no protected-consumer inventory")
			}
			if got := cfg.NATS.Protected.Projects(); !slices.Equal(got, []string{"INFRA", "AB2"}) {
				t.Errorf("projects = %v", got)
			}
			if got := cfg.NATS.Protected.ListenerMachineIDs(); !slices.Equal(got, []string{"other-machine", "example-machine"}) {
				t.Errorf("listener machine ids = %v", got)
			}
		})
	}
	t.Run("a JSON array preserves static listener ids", func(t *testing.T) {
		e := full()
		e["BROKER_NATS_LISTENER_MACHINE_IDS"] = `json=["example-machine", "example host", "example/host", "hub.*"]`
		cfg, err := Load(env(e))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.NATS.Protected.ListenerMachineIDs(); !slices.Equal(got, []string{"example-machine", "example host", "example/host", "hub.*"}) {
			t.Fatalf("listener machine ids = %v", got)
		}
		denied := cfg.NATS.Protected.Deny(natsgrant.Daemon(), natsgrant.DaemonOwner()).PublishDeny
		for _, durable := range []string{"listener-example-machine", "listener-example-host", "listener-example%2Fhost", "listener-hub%2E%2A"} {
			if !slices.Contains(denied, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+durable) {
				t.Fatalf("the daemon can create static listener durable %s", durable)
			}
		}
	})
	for raw, ids := range map[string][]string{
		"[":                          {"["},
		"[host-a] hub-b":             {"[host-a]", "hub-b"},
		`["host-a"]`:                 {`["host-a"]`},
		`["host-a",]`:                {`["host-a"`, "]"},
		" \tjson=[\"example host\"]": {"example host"},
	} {
		t.Run("legacy or marked JSON "+raw, func(t *testing.T) {
			e := full()
			e["BROKER_NATS_LISTENER_MACHINE_IDS"] = raw
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.NATS.Protected.ListenerMachineIDs(); !slices.Equal(got, ids) {
				t.Fatalf("listener machine ids = %v, want %v", got, ids)
			}
		})
	}
	firstHalf, secondHalf := seeds[0][:29], seeds[0][29:]
	for index, row := range []struct{ variable, value string }{
		{"BROKER_NATS_LEGION_PROJECTS", ""},
		{"BROKER_NATS_LEGION_PROJECTS", " , \t\n,"},
		{"BROKER_NATS_LEGION_PROJECTS", "infra"},
		{"BROKER_NATS_LEGION_PROJECTS", "INFRA INFRA"},
		{"BROKER_NATS_LEGION_PROJECTS", "INFRA " + seeds[0]},
		{"BROKER_NATS_LEGION_PROJECTS", "INFRA " + firstHalf + "\n" + secondHalf},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", ""},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", " , \t\n,"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", "example-*"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", "example%2Ehost"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", "example-machine example-machine"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", "host/a"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", "-"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", "ci-repairs"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", "example-machine " + seeds[0]},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", firstHalf + "\n" + secondHalf},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", firstHalf + "," + secondHalf},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=["` + firstHalf + `", "` + secondHalf + `"]`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=["example-machine",]`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=[]`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=null`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=[null]`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json={}`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=["example-machine", 1]`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=["example-machine"] trailing`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=["a b", "a-b"]`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=["ci-repairs"]`},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", `json=["ci repairs"]`},
	} {
		t.Run(row.variable+"/"+strconv.Itoa(index), func(t *testing.T) {
			e := full()
			e[row.variable] = row.value
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), row.variable) {
				t.Fatalf("want refusal naming %s, got %v", row.variable, err)
			}
			for _, text := range append(slices.Clone(seeds), firstHalf, secondHalf) {
				if strings.Contains(err.Error(), text) {
					t.Fatal("the refusal prints a seed or a part of one")
				}
			}
			if strings.Contains(row.value, seeds[0]) && !strings.Contains(err.Error(), "2") {
				t.Errorf("the seed refusal names no entry position: %v", err)
			}
		})
	}
	for _, kind := range []string{"listener", "webhook-listener", "dispatch", "edge-listener"} {
		t.Run("unlisted "+kind+" machine", func(t *testing.T) {
			e := full()
			e["BROKER_NATS_SERVICES"] = kind + "/dev-stack/*=system:serviceaccount:example-ns:example-listener"
			e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "https://issuer.example", "example-broker"
			e["BROKER_NATS_K8S_AUDIENCE"] = "example-nats"
			if kind == "edge-listener" {
				e["BROKER_NATS_SERVICES"] = strings.Replace(e["BROKER_NATS_SERVICES"], "/*=", "/INFRA=", 1)
			}
			_, err := Load(env(e))
			for _, word := range []string{"BROKER_NATS_LISTENER_MACHINE_IDS", "BROKER_NATS_SERVICES", "dev-stack"} {
				if err == nil || !strings.Contains(err.Error(), word) {
					t.Fatalf("want refusal naming %s, got %v", word, err)
				}
			}
			e["BROKER_NATS_LISTENER_MACHINE_IDS"] += " dev-stack"
			if _, err := Load(env(e)); err != nil {
				t.Fatalf("the listed machine was refused: %v", err)
			}
		})
	}
	for _, row := range []struct {
		name, entry, refusal string
		off                  bool
	}{
		{"a listener's machine id that the list omits", "listener/" + seeds[0] + "/*", "BROKER_NATS_SERVICES entry 2 ", false},
		{"an edge listener's machine id that the list omits", "edge-listener/" + seeds[0] + "/INFRA", "BROKER_NATS_SERVICES entry 2 ", false},
		{"a proof-frontier project", "proof-frontier/-/" + seeds[0], "BROKER_NATS_SERVICES entry 2 ", false},
		{"an edge listener's project", "edge-listener/example-machine/" + seeds[0], "BROKER_NATS_SERVICES entry 2 ", false},
		{"a listener's entry with no hub", "listener/" + seeds[0] + "/*", "BROKER_NATS_SERVICES entry 2 ", true},
		{"an edge listeners' list with the auth service off", "edge-listener/" + seeds[0] + "/INFRA", "BROKER_NATS_SERVICES entry 2 ", true},
		{"two entries", "listener/" + firstHalf + "\n" + secondHalf + "/*", "BROKER_NATS_SERVICES: ", false},
	} {
		t.Run("a seed in "+row.name, func(t *testing.T) {
			e := full()
			e["BROKER_NATS_K8S_AUDIENCE"] = "example-nats"
			if row.off {
				e = validEnv()
			}
			e["BROKER_NATS_SERVICES"] = "edge-listener/example-machine/INFRA=system:serviceaccount:example-ns:example-edge " +
				row.entry + "=system:serviceaccount:example-ns:example-service"
			e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "https://issuer.example", "example-broker"
			_, err := Load(env(e))
			if err == nil {
				t.Fatal("the entry was taken")
			}
			for _, text := range []string{seeds[0], firstHalf, secondHalf} {
				if strings.Contains(err.Error(), text) {
					t.Fatal("the refusal prints a seed or a part of one")
				}
			}
			if !strings.HasPrefix(err.Error(), row.refusal) {
				t.Fatalf("the refusal is %q, want one that starts with %q", err, row.refusal)
			}
		})
	}
	for _, row := range []struct {
		kind    string
		refused bool
	}{{"proof-frontier/-", true}, {"edge-listener/example-machine", false}} {
		t.Run("a project the list lacks in "+row.kind, func(t *testing.T) {
			e := full()
			e["BROKER_NATS_SERVICES"] = row.kind + "/INFRA,OTHER=system:serviceaccount:example-ns:example-service"
			e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "https://issuer.example", "example-broker"
			e["BROKER_NATS_K8S_AUDIENCE"] = "example-nats"
			_, err := Load(env(e))
			if !row.refused {
				if err != nil {
					t.Fatalf("the entry was refused: %v", err)
				}
				return
			}
			for _, word := range []string{"BROKER_NATS_LEGION_PROJECTS", "BROKER_NATS_SERVICES", "OTHER"} {
				if err == nil || !strings.Contains(err.Error(), word) {
					t.Fatalf("want refusal naming %s, got %v", word, err)
				}
			}
			e["BROKER_NATS_LEGION_PROJECTS"] += " OTHER"
			if _, err := Load(env(e)); err != nil {
				t.Fatalf("the listed project was refused: %v", err)
			}
		})
	}
	for _, variables := range [][]string{
		{"BROKER_NATS_LEGION_PROJECTS"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS"},
		{"BROKER_NATS_LEGION_PROJECTS", "BROKER_NATS_LISTENER_MACHINE_IDS"},
	} {
		t.Run(strings.Join(variables, " and ")+" are not read with the auth service off", func(t *testing.T) {
			e := validEnv()
			for _, variable := range variables {
				e[variable] = "not/a-list-entry"
			}
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatalf("a start with the auth service off read the variable: %v", err)
			}
			if cfg.NATS.Enabled() || cfg.NATS.Protected != nil {
				t.Fatalf("the variable alone configured an auth service: %+v", cfg.NATS)
			}
		})
	}
	for _, setting := range []string{"BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE", NATSAccountVariable, NATSClickHouseIssuerVariable, natslayout.KindsVariable} {
		t.Run("partial auth configuration "+setting, func(t *testing.T) {
			e := validEnv()
			e[setting] = full()[setting]
			switch setting {
			case NATSAccountVariable:
				e[setting] = "CLIENTS"
			case natslayout.KindsVariable:
				e[setting] = natslayout.KindSession
			}
			if setting == NATSClickHouseIssuerVariable {
				pair, err := nkeys.CreateAccount()
				if err != nil {
					t.Fatal(err)
				}
				e[setting], err = pair.PublicKey()
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, variables := range [][]string{
				nil,
				{"BROKER_NATS_LEGION_PROJECTS"},
				{"BROKER_NATS_LISTENER_MACHINE_IDS"},
				{"BROKER_NATS_LEGION_PROJECTS", "BROKER_NATS_LISTENER_MACHINE_IDS"},
			} {
				for _, variable := range []string{"BROKER_NATS_LEGION_PROJECTS", "BROKER_NATS_LISTENER_MACHINE_IDS"} {
					delete(e, variable)
				}
				for _, variable := range variables {
					e[variable] = "not/a-list-entry"
				}
				if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_NATS_URLS") {
					t.Fatalf("partial auth configuration was treated as off: %v", err)
				}
			}
		})
	}
	t.Run("auth service off", func(t *testing.T) {
		cfg, err := Load(env(validEnv()))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.NATS.Enabled() || cfg.NATS.Protected != nil {
			t.Fatalf("configured an auth service without its settings: %+v", cfg.NATS)
		}
	})
}
