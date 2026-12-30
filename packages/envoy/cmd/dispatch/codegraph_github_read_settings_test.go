package main

import (
	"encoding/base64"
	"maps"
	"testing"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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
	settings[codegraphSetting+"PRIVATE_SOURCES"] = "github.com/example/sandbox"
	settings[codegraphSetting+"GITHUB_READ_BROKER_PROFILE"] = "EXAMPLE_SCHEDULER_GITHUB_READ"
	settings[codegraphSetting+"GITHUB_READ_BROKER_SERVICE"] = "example-scheduler"
	settings["DISPATCH_AGENT_SECRETS_URL"] = "https://secrets.example.test"
	settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "projected-token", "eyJhbGciOiJSUzI1NiJ9."+claims+".c2ln\n")
	settings["DISPATCH_BROKER_URL"] = "https://secrets.example.test"
	settings["DISPATCH_BROKER_PROXY_URL"] = "http://airlock.example.test:3128"
	settings["DISPATCH_BROKER_CA_FILE"] = writeFile(t, "airlock-ca.crt", string(authority.CertificatePEM()))
	return settings
}

func TestCodegraphGitHubReadSettingsRefuseAnIncompleteAirlockRead(t *testing.T) {
	t.Parallel()
	const profile = codegraphSetting + "GITHUB_READ_BROKER_PROFILE"
	const service = codegraphSetting + "GITHUB_READ_BROKER_SERVICE"
	base := codegraphGitHubReadSettings(t)
	boot := resolveWith(t, base)
	if boot.Codegraph.gitHubReadProfile != base[profile] || boot.Codegraph.gitHubReadService != base[service] {
		t.Fatalf("the complete settings configured profile %q and service %q", boot.Codegraph.gitHubReadProfile, boot.Codegraph.gitHubReadService)
	}
	for _, row := range []struct {
		name, naming string
		change       func(map[string]string)
	}{
		{"test-only mode", profile, func(s map[string]string) { s[codegraphSetting+"TEST_ONLY"] = "1" }},
		{"only the service", profile + " is required", func(s map[string]string) { delete(s, profile) }},
		{"no broker name", profile, func(s map[string]string) { s[profile] = "not a profile" }},
		{"the results token's reserved name", profile, func(s map[string]string) { s[profile] = oauthwire.AirlockResultsName }},
		{"the builder's profile", profile, func(s map[string]string) { s[profile] = s[codegraphSetting+"BROKER_PROFILE"] }},
		{"no service", service, func(s map[string]string) { delete(s, service) }},
		{"an invalid service", service, func(s map[string]string) { s[service] = "Not A Service" }},
		{"the person service", service, func(s map[string]string) { s[service] = "person" }},
		{"the shared service", service, func(s map[string]string) { s[service] = "shared" }},
		{"no private sources", codegraphSetting + "PRIVATE_SOURCES", func(s map[string]string) { delete(s, codegraphSetting+"PRIVATE_SOURCES") }},
		{"an unnormalized private source", codegraphSetting + "PRIVATE_SOURCES", func(s map[string]string) {
			s[codegraphSetting+"PRIVATE_SOURCES"] = "github.com/Example/Sandbox"
		}},
		{"no pod identity broker", "DISPATCH_AGENT_SECRETS_URL is required with " + profile, func(s map[string]string) { delete(s, "DISPATCH_AGENT_SECRETS_URL") }},
		{"no pod identity token", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE is required with " + profile, func(s map[string]string) {
			delete(s, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE")
		}},
		{"no airlock broker", "DISPATCH_BROKER_URL", func(s map[string]string) { delete(s, "DISPATCH_BROKER_URL") }},
		{"no airlock proxy", "DISPATCH_BROKER_PROXY_URL", func(s map[string]string) { delete(s, "DISPATCH_BROKER_PROXY_URL") }},
		{"no airlock authority", "DISPATCH_BROKER_CA_FILE", func(s map[string]string) { delete(s, "DISPATCH_BROKER_CA_FILE") }},
		{"no airlock settings at all", "DISPATCH_BROKER_URL is required with " + profile, func(s map[string]string) {
			delete(s, "DISPATCH_BROKER_URL")
			delete(s, "DISPATCH_BROKER_PROXY_URL")
			delete(s, "DISPATCH_BROKER_CA_FILE")
		}},
		{"an untrusted GitHub API", "DISPATCH_GITHUB_API_BASE", func(s map[string]string) { s["DISPATCH_GITHUB_API_BASE"] = "http://api.github.test" }},
		{"discovery-only mode", profile, func(s map[string]string) {
			for name := range bundleFixtureSettings() {
				delete(s, codegraphSetting+name)
			}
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
