//go:build linux

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient"
)

// TestTheHelperDropsEveryTrailingSlashOfTheBrokerURL: loadConfig reads AGENT_SECRETS_URL the way
// the clients do, so the proof the helper signs names the path the broker serves.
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

// TestInstallWritesTheBrokerURLWithNoTrailingSlash: the unit is where that typo persists, since
// every later start of the helper reads the line install wrote.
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
