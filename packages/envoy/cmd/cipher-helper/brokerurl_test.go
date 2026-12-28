//go:build linux

package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient"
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

func TestTheHelperRefusesABrokerAtASpellingOfLocalhostThatGoSendsToAProxy(t *testing.T) {
	for given, refused := range map[string]bool{
		"http://LOCALHOST:8443":      true,
		"http://localhost:8443":      false,
		"http://broker.example.test": false,
	} {
		_, err := loadConfig(env(map[string]string{
			"HOME":                    "/home/u",
			"XDG_RUNTIME_DIR":         "/run/user/7",
			cipherclient.BrokerURLVar: given,
		}))
		if (err != nil) != refused || (refused && (!strings.Contains(err.Error(), cipherclient.BrokerURLVar) || !strings.Contains(err.Error(), "HTTP_PROXY"))) {
			t.Errorf("loadConfig with %s=%q = %v, want a refusal naming the setting and the proxy: %t", cipherclient.BrokerURLVar, given, err, refused)
		}
	}
}
