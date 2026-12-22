package config

import (
	"strings"
	"testing"
)

// TestProjectRepositoriesSettingsComeTogether pins BROKER_PROJECT_REPOSITORIES_URL and
// BROKER_PROJECT_REPOSITORIES_TOKEN_FILE: neither set is a broker that reads no project's
// repositories; both set are read as given, the URL without the slashes it ends in, whether or not
// BROKER_PROJECT_ACCESS_URL is set, since they name a reader of their own; one alone refuses the
// start naming the other; and a URL that is no absolute http(s) URL refuses the start naming the
// setting.
func TestProjectRepositoriesSettingsComeTogether(t *testing.T) {
	cfg, err := Load(env(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProjectRepositoriesURL != "" || cfg.ProjectRepositoriesTokenFile != "" {
		t.Fatalf("with neither set the broker reads URL %q and token file %q; want both empty", cfg.ProjectRepositoriesURL, cfg.ProjectRepositoriesTokenFile)
	}

	e := validEnv()
	e["BROKER_PROJECT_REPOSITORIES_URL"] = "http://dispatch.internal.example:8766//"
	e["BROKER_PROJECT_REPOSITORIES_TOKEN_FILE"] = "/var/run/secrets/dispatch-repositories/token"
	if cfg, err = Load(env(e)); err != nil {
		t.Fatal(err)
	}
	if cfg.ProjectRepositoriesURL != "http://dispatch.internal.example:8766" || cfg.ProjectRepositoriesTokenFile != "/var/run/secrets/dispatch-repositories/token" {
		t.Fatalf("with both set the broker reads URL %q and token file %q; want the URL without its trailing slashes and the file as given", cfg.ProjectRepositoriesURL, cfg.ProjectRepositoriesTokenFile)
	}
	if cfg.ProjectAccessURL != "" || cfg.ProjectAccessTokenFile != "" {
		t.Fatalf("the repositories settings set the project access ones: URL %q, token file %q; want both empty", cfg.ProjectAccessURL, cfg.ProjectAccessTokenFile)
	}
	// A deployment's Dispatch inside its private network, reached over plain http by an address
	// of that network, is taken as given.
	private := validEnv()
	private["BROKER_PROJECT_REPOSITORIES_URL"] = "http://10.90.0.19:8766"
	private["BROKER_PROJECT_REPOSITORIES_TOKEN_FILE"] = "/var/run/secrets/dispatch-repositories/token"
	if cfg, err := Load(env(private)); err != nil || cfg.ProjectRepositoriesURL != "http://10.90.0.19:8766" {
		t.Fatalf("Load(BROKER_PROJECT_REPOSITORIES_URL=http://10.90.0.19:8766) = URL %q, %v; want the URL as given", cfg.ProjectRepositoriesURL, err)
	}

	for set, missing := range map[string]string{
		"BROKER_PROJECT_REPOSITORIES_URL":        "BROKER_PROJECT_REPOSITORIES_TOKEN_FILE",
		"BROKER_PROJECT_REPOSITORIES_TOKEN_FILE": "BROKER_PROJECT_REPOSITORIES_URL",
	} {
		alone := validEnv()
		alone[set] = e[set]
		alone["BROKER_PROJECT_ACCESS_URL"] = "http://dispatch.internal.example:8766"
		alone["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = "/var/run/secrets/dispatch-access/token"
		_, err := Load(env(alone))
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("Load(%s alone, beside the project access settings) = %v; want a refusal naming %s", set, err, missing)
		}
	}

	for _, bad := range []string{"dispatch.internal.example", "//dispatch.internal.example", "ftp://dispatch.internal.example", "http://", "http://%zz"} {
		e := validEnv()
		e["BROKER_PROJECT_REPOSITORIES_URL"] = bad
		e["BROKER_PROJECT_REPOSITORIES_TOKEN_FILE"] = "/var/run/secrets/dispatch-repositories/token"
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), "BROKER_PROJECT_REPOSITORIES_URL") || !strings.Contains(err.Error(), "absolute http(s) URL") {
			t.Errorf("Load(BROKER_PROJECT_REPOSITORIES_URL=%q) = %v; want a refusal naming the variable", bad, err)
		}
	}
}
