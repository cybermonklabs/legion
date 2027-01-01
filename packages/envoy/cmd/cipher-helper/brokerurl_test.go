//go:build linux

package main

import (
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheHelperDropsEveryTrailingSlashOfTheBrokerURL(t *testing.T) {
	const want = "https://secrets.internal.example"
	for _, given := range []string{
		want,
		want + "/",
		want + "//",
		want + "///",
	} {
		cfg, err := loadConfig(env(map[string]string{
			"HOME":                    "/home/u",
			"XDG_RUNTIME_DIR":         "/run/user/7",
			cipherclient.BrokerURLVar: given,
		}))
		if err != nil {
			t.Fatalf("loadConfig with %s=%q: %v", cipherclient.BrokerURLVar, given, err)
		}
		if cfg.URL.Raw() != want {
			t.Errorf("loadConfig with %s=%q gave URL %q, want %q: a proof signed for that path is refused LAUNCHER_INVALID and the helper clears the credential",
				cipherclient.BrokerURLVar, given, cfg.URL.Raw(), want)
		}
	}
}

func TestInstallWritesTheBrokerURLWithNoTrailingSlash(t *testing.T) {
	const want = "https://secrets.example"
	for _, given := range []string{want, want + "/", want + "//", want + "///"} {
		r := newInstallRig(t)
		if err := r.run("--url", given); err != nil {
			t.Fatalf("install --url %q: %v", given, err)
		}
		if got := installedEnvironment(t, r)[cipherclient.BrokerURLVar]; got != want {
			t.Errorf("install --url %q gives the unit's helper %s=%q, want %q: the unit is read at every start of the helper",
				given, cipherclient.BrokerURLVar, got, want)
		}
	}
}

func TestServeRefusesABrokerAtASpellingOfLocalhostThatGoSendsToAProxy(t *testing.T) {
	dir := shortTempDir(t)
	cfg, err := loadConfig(env(map[string]string{"HOME": dir, "XDG_RUNTIME_DIR": dir, cipherclient.BrokerURLVar: "http://LOCALHOST:8443"}))
	if err != nil {
		t.Fatal(err)
	}
	var served error
	testwait.Returns(t, "serve to refuse http://LOCALHOST", func() { served = serve(cfg) })
	if served == nil || !strings.HasPrefix(served.Error(), cipherclient.BrokerURLVar+" is plain http") || !strings.Contains(served.Error(), "HTTP_PROXY") {
		t.Fatalf("serve with http://LOCALHOST: %v; want a refusal naming %s and the proxy", served, cipherclient.BrokerURLVar)
	}
}

func TestInstallChecksTheBrokerURLThatItWrites(t *testing.T) {
	const proxied, broker = "http://LOCALHOST:8443", "https://broker.example.test"
	for _, row := range []struct{ name, environment, flag, refused string }{
		{"a good --url over a proxied environment", proxied, broker, ""},
		{"a proxied --url over a good environment", broker, proxied, "--url"},
		{"a proxied environment alone", proxied, "", cipherclient.BrokerURLVar},
		{"plain http to this machine", "", "http://localhost:8443", ""},
		{"plain http to another host", "", "http://broker.example.test", ""},
		{"a good --url in white space", "", "\u00a0" + broker + "/ ", ""},
		{"a proxied --url after a non-breaking space", "", "\u00a0" + proxied, "--url"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newInstallRig(t)
			r.env[cipherclient.BrokerURLVar] = row.environment
			var args []string
			if row.flag != "" {
				args = []string{"--url", row.flag}
			}
			err := r.run(args...)
			if row.refused == "" {
				if err != nil {
					t.Fatalf("install: %v", err)
				}
				if got := installedEnvironment(t, r)[cipherclient.BrokerURLVar]; got != strings.Trim(row.flag, "\u00a0/ ") {
					t.Fatalf("the unit's helper has %s=%q for %q", cipherclient.BrokerURLVar, got, row.flag)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), row.refused+" is plain http") || !strings.Contains(err.Error(), "HTTP_PROXY") {
				t.Fatalf("install: %v; want a refusal naming %s and the proxy", err, row.refused)
			}
			if _, statErr := os.Stat(r.unit); statErr == nil {
				t.Fatal("install wrote a unit whose helper refuses its own broker")
			}
		})
	}
}
