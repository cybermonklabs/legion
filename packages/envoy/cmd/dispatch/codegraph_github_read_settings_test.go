package main

import (
	"encoding/base64"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func codegraphGitHubReadSettings(t *testing.T) map[string]string {
	t.Helper()
	authority, err := ciphertest.NewProxyAuthority("codegraph settings test authority")
	if err != nil {
		t.Fatal(err)
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"system:serviceaccount:example:codegraph-bases","kubernetes.io":{"pod":{"uid":"pod-uid"}}}`))
	settings := map[string]string{}
	for name, value := range bundleFixtureSettings() {
		settings[codegraphSetting+name] = value
	}
	settings["DISPATCH_ROLES"] = "codegraph-bases"
	settings[codegraphSetting+"PRIVATE_SOURCES"] = "github.com/example/sandbox,github.com/partner/widgets"
	settings[codegraphSetting+"GITHUB_READ_BROKER_PROFILES"] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,other=EXAMPLE_OTHER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ"
	settings[codegraphSetting+"GITHUB_READ_BROKER_SERVICE"] = "example-scheduler"
	settings["DISPATCH_AGENT_SECRETS_URL"] = "https://secrets.example.test"
	settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "projected-token", "eyJhbGciOiJSUzI1NiJ9."+claims+".c2ln\n")
	settings["DISPATCH_BROKER_URL"] = "https://secrets.example.test"
	settings["DISPATCH_BROKER_PROXY_URL"] = "http://airlock.example.test:3128"
	settings["DISPATCH_BROKER_CA_FILE"] = writeFile(t, "airlock-ca.crt", string(authority.CertificatePEM()))
	return settings
}

func TestCodegraphGitHubReadSettingsMapEachOwnerToItsProfile(t *testing.T) {
	t.Parallel()
	base := codegraphGitHubReadSettings(t)
	want := map[string]string{"example": "EXAMPLE_SCHEDULER_GITHUB_READ", "other": "EXAMPLE_OTHER_GITHUB_READ", "partner": "EXAMPLE_PARTNER_GITHUB_READ"}
	for _, row := range []struct {
		name   string
		change func(map[string]string)
	}{
		{"the complete settings", func(map[string]string) {}},
		{"spaces around each entry", func(s map[string]string) {
			s[codegraphSetting+"GITHUB_READ_BROKER_PROFILES"] = " example = EXAMPLE_SCHEDULER_GITHUB_READ , other=EXAMPLE_OTHER_GITHUB_READ,partner=EXAMPLE_PARTNER_GITHUB_READ "
		}},
		{"no private sources", func(s map[string]string) { delete(s, codegraphSetting+"PRIVATE_SOURCES") }},
		{"test-only mode", func(s map[string]string) { s[codegraphSetting+"TEST_ONLY"] = "1" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings := maps.Clone(base)
			row.change(settings)
			boot := resolveWith(t, settings)
			if !maps.Equal(boot.Codegraph.gitHubReadProfiles, want) || boot.Codegraph.gitHubReadService != "example-scheduler" {
				t.Fatalf("the settings configured profiles %v and service %q, want %v", boot.Codegraph.gitHubReadProfiles, boot.Codegraph.gitHubReadService, want)
			}
		})
	}
}

func TestCodegraphGitHubReadSettingsRefuseAnIncompleteAirlockRead(t *testing.T) {
	t.Parallel()
	const profiles = codegraphSetting + "GITHUB_READ_BROKER_PROFILES"
	const service = codegraphSetting + "GITHUB_READ_BROKER_SERVICE"
	const sources = codegraphSetting + "PRIVATE_SOURCES"
	base := codegraphGitHubReadSettings(t)
	resolveWith(t, base)
	for _, row := range []struct {
		name, naming string
		change       func(map[string]string)
	}{
		{"only the service", profiles + " is required", func(s map[string]string) { delete(s, profiles) }},
		{"an entry with no owner", profiles, func(s map[string]string) { s[profiles] = "=EXAMPLE_SCHEDULER_GITHUB_READ" }},
		{"an entry with no profile", profiles, func(s map[string]string) { s[profiles] = "example=" }},
		{"an entry with no equals sign", profiles, func(s map[string]string) { s[profiles] = "EXAMPLE_SCHEDULER_GITHUB_READ" }},
		{"an empty entry", profiles, func(s map[string]string) {
			s[profiles] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,,partner=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"an owner in upper case", profiles, func(s map[string]string) { s[profiles] = "Example=EXAMPLE_SCHEDULER_GITHUB_READ" }},
		{"an owner that is no GitHub login", profiles, func(s map[string]string) { s[profiles] = "-example=EXAMPLE_SCHEDULER_GITHUB_READ" }},
		{"an owner named twice", profiles, func(s map[string]string) {
			s[profiles] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,example=EXAMPLE_PARTNER_GITHUB_READ"
		}},
		{"two owners with one profile", profiles + ": entries 1 and 2 name the same profile: each owner needs a profile of its own account", func(s map[string]string) {
			s[profiles] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=EXAMPLE_SCHEDULER_GITHUB_READ"
		}},
		{"no broker name", profiles, func(s map[string]string) { s[profiles] = "example=not a profile" }},
		{"the results token's reserved name", profiles, func(s map[string]string) { s[profiles] = "example=" + oauthwire.AirlockResultsName }},
		{"the builder's profile", profiles, func(s map[string]string) {
			s[profiles] = "example=EXAMPLE_SCHEDULER_GITHUB_READ,partner=" + s[codegraphSetting+"BROKER_PROFILE"]
		}},
		{"a private source whose owner no entry covers", sources, func(s map[string]string) {
			s[sources] = "github.com/example/sandbox,github.com/stranger/widgets"
		}},
		{"no service", service, func(s map[string]string) { delete(s, service) }},
		{"an invalid service", service, func(s map[string]string) { s[service] = "Not A Service" }},
		{"the person service", service, func(s map[string]string) { s[service] = "person" }},
		{"the shared service", service, func(s map[string]string) { s[service] = "shared" }},
		{"an unnormalized private source", sources, func(s map[string]string) { s[sources] = "github.com/Example/Sandbox" }},
		{"no pod identity broker", "DISPATCH_AGENT_SECRETS_URL is required with " + profiles, func(s map[string]string) { delete(s, "DISPATCH_AGENT_SECRETS_URL") }},
		{"a pod identity broker on port 0", "DISPATCH_AGENT_SECRETS_URL must omit the port", func(s map[string]string) { s["DISPATCH_AGENT_SECRETS_URL"] = "https://secrets.example.test:0" }},
		{"a pod identity broker named by Kubernetes expansion", "DISPATCH_AGENT_SECRETS_URL must not contain Kubernetes environment expansion", func(s map[string]string) {
			s["DISPATCH_AGENT_SECRETS_URL"] = "https://$(BROKER_HOST)"
		}},
		{"no pod identity token", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE is required with " + profiles, func(s map[string]string) {
			delete(s, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE")
		}},
		{"no airlock broker", "DISPATCH_BROKER_URL", func(s map[string]string) { delete(s, "DISPATCH_BROKER_URL") }},
		{"no airlock proxy", "DISPATCH_BROKER_PROXY_URL", func(s map[string]string) { delete(s, "DISPATCH_BROKER_PROXY_URL") }},
		{"no airlock authority", "DISPATCH_BROKER_CA_FILE", func(s map[string]string) { delete(s, "DISPATCH_BROKER_CA_FILE") }},
		{"no airlock settings at all", "DISPATCH_BROKER_URL is required with " + profiles, func(s map[string]string) {
			delete(s, "DISPATCH_BROKER_URL")
			delete(s, "DISPATCH_BROKER_PROXY_URL")
			delete(s, "DISPATCH_BROKER_CA_FILE")
		}},
		{"an untrusted GitHub API", "DISPATCH_GITHUB_API_BASE", func(s map[string]string) { s["DISPATCH_GITHUB_API_BASE"] = "http://api.github.test" }},
		{"discovery-only mode", profiles, func(s map[string]string) {
			for name := range bundleFixtureSettings() {
				delete(s, codegraphSetting+name)
			}
			delete(s, sources)
			s[codegraphSetting+"DISCOVERY_ONLY"] = "1"
			s[codegraphSetting+"MANAGER_PROJECT"], s[codegraphSetting+"MANAGER_LOCATION"], s[codegraphSetting+"MANAGER_CLUSTER"] = "p", "l", "c"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings := maps.Clone(base)
			row.change(settings)
			refusedWith(t, settings, row.naming)
		})
	}
}

func TestCodegraphGitHubReadSettingsRefusalNamesTheEntryAndEchoesNoValue(t *testing.T) {
	t.Parallel()
	const profiles = codegraphSetting + "GITHUB_READ_BROKER_PROFILES"
	const pasted, login = "pasted:marker/7f3e", "pasted-marker-7f3e"
	base := codegraphGitHubReadSettings(t)
	base[codegraphSetting+"PRIVATE_SOURCES"] = "github.com/example/sandbox"
	for _, row := range []struct{ name, value, marker, entry string }{
		{"an owner that is no GitHub login", "example=EXAMPLE_SCHEDULER_GITHUB_READ," + pasted + "=EXAMPLE_PARTNER_GITHUB_READ", pasted, "entry 2"},
		{"an owner in upper case", "example=EXAMPLE_SCHEDULER_GITHUB_READ," + strings.ToUpper(login) + "=EXAMPLE_PARTNER_GITHUB_READ", strings.ToUpper(login), "entry 2"},
		{"an owner named twice", login + "=EXAMPLE_SCHEDULER_GITHUB_READ,example=EXAMPLE_PARTNER_GITHUB_READ," + login + "=EXAMPLE_OTHER_GITHUB_READ", login, "entry 3"},
		{"an owner with no broker name", "example=EXAMPLE_SCHEDULER_GITHUB_READ," + login + "=not a profile", login, "entry 2"},
		{"an owner with the builder's profile", "example=EXAMPLE_SCHEDULER_GITHUB_READ," + login + "=" + base[codegraphSetting+"BROKER_PROFILE"], login, "entry 2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := maps.Clone(base)
			settings[profiles] = row.value
			_, err := resolveBootConfig(bootEnvironment(settings))
			if err == nil || !strings.Contains(err.Error(), profiles) || !strings.Contains(err.Error(), row.entry) || strings.Contains(err.Error(), row.marker) {
				t.Fatalf("resolveBootConfig with %s=%q: %v; want a refusal of %s naming %s, without %q", profiles, row.value, err, profiles, row.entry, row.marker)
			}
		})
	}
}

func TestCodegraphSchedulerReadsGitHubWithExactlyOneCredential(t *testing.T) {
	t.Parallel()
	const profiles = codegraphSetting + "GITHUB_READ_BROKER_PROFILES"
	_, pem := githubtest.Key(t)
	key := &auth.AppConfig{ClientID: "Iv1.example", PEM: pem}
	withProfiles := codegraphGitHubReadSettings(t)
	withoutProfiles := maps.Clone(withProfiles)
	delete(withoutProfiles, profiles)
	delete(withoutProfiles, codegraphSetting+"GITHUB_READ_BROKER_SERVICE")
	testOnly := func(settings map[string]string) map[string]string {
		settings = maps.Clone(settings)
		settings[codegraphSetting+"TEST_ONLY"] = "1"
		return settings
	}
	neither := []string{"DISPATCH_APP_PEM_B64", profiles}
	for _, row := range []struct {
		name     string
		settings map[string]string
		app      *auth.AppConfig
		naming   []string
	}{
		{"neither", withoutProfiles, nil, neither},
		{"neither in test-only mode", testOnly(withoutProfiles), nil, neither},
		{"an App with no key", withoutProfiles, &auth.AppConfig{ClientID: "Iv1.example"}, neither},
		{"the App key", withoutProfiles, key, nil},
		{"the read profiles", withProfiles, nil, nil},
		{"the read profiles in test-only mode", testOnly(withProfiles), nil, nil},
		{"both", withProfiles, key, []string{"App key", profiles}},
		{"discovery-only mode", stagingBootSettings(), nil, nil},
		{"the serving roles", nil, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := refuseCodegraphGitHubCredential(resolveWith(t, row.settings), row.app)
			if row.naming == nil {
				if err != nil {
					t.Fatalf("the scheduler refused its GitHub credential: %v", err)
				}
				return
			}
			if err == nil || slices.ContainsFunc(row.naming, func(name string) bool { return !strings.Contains(err.Error(), name) }) {
				t.Fatalf("the scheduler's GitHub credential: %v, want a refusal naming %q", err, row.naming)
			}
		})
	}
}

// Not parallel: t.Setenv points HOME, where config check reads the App's credential file, at an empty directory.
func TestConfigCheckNamesTheCodegraphSchedulersGitHubCredentials(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const profiles = codegraphSetting + "GITHUB_READ_BROKER_PROFILES"
	_, pem := githubtest.Key(t)
	withProfiles := codegraphGitHubReadSettings(t)
	withoutProfiles := maps.Clone(withProfiles)
	delete(withoutProfiles, profiles)
	delete(withoutProfiles, codegraphSetting+"GITHUB_READ_BROKER_SERVICE")
	withKey := func(settings map[string]string) map[string]string {
		settings = maps.Clone(settings)
		settings["DISPATCH_APP_CLIENT_ID"], settings["DISPATCH_APP_PEM_B64"] = "Iv1.example", pem
		return settings
	}
	malformed := maps.Clone(withProfiles)
	malformed[profiles] = "Example=EXAMPLE_SCHEDULER_GITHUB_READ"
	for _, row := range []struct {
		name     string
		settings map[string]string
		want     map[string]string
	}{
		{"neither", withoutProfiles, map[string]string{"DISPATCH_APP_PEM_B64": "required", profiles: "required"}},
		{"both", withKey(withProfiles), map[string]string{profiles: "conflict"}},
		{"malformed read profiles", malformed, map[string]string{profiles: "invalid"}},
		{"the App key", withKey(withoutProfiles), map[string]string{}},
		{"the read profiles", withProfiles, map[string]string{}},
		{"discovery-only mode", stagingBootSettings(), map[string]string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, _, problems := collectConfig(bootEnvironment(row.settings), nil)
			got := map[string]string{}
			for _, problem := range problems {
				got[problem.Name] = problem.Class
			}
			if !maps.Equal(got, row.want) {
				t.Fatalf("config check found %v, want %v", got, row.want)
			}
		})
	}
}

func TestCodegraphSchedulerWithNoGitHubCredentialExitsBeforeItConnects(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	settings := map[string]string{"DISPATCH_ROLES": "codegraph-bases", "DATABASE_URL": "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"}
	for name, value := range bundleFixtureSettings() {
		settings[codegraphSetting+name] = value
	}
	code, out, errOut := runReleaseCommand(t, settings)
	if code != 1 || !strings.Contains(errOut, "DISPATCH_APP_PEM_B64") || !strings.Contains(errOut, codegraphSetting+"GITHUB_READ_BROKER_PROFILES") {
		t.Fatalf("a scheduler with no GitHub credential: exit %d\n%s%s\nwant exit 1 naming the App key and the read profiles", code, out, errOut)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the refused scheduler made %d connections, want none", n)
	}
}
