package main

import (
	"bytes"
	"encoding/base64"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

func TestGitHubComparisonReaderRequiresBroker(t *testing.T) {
	t.Parallel()
	_, err := resolveBootConfig(bootEnvironment(map[string]string{
		"DISPATCH_GITHUB_READ_BROKER_PROFILE": "EXAMPLE_GITHUB_READ",
		"DISPATCH_GITHUB_READ_REPOSITORY":     "example/widgets",
		"DISPATCH_GITHUB_READ_BROKER_SERVICE": "example-results",
	}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_AGENT_SECRETS_URL") {
		t.Fatalf("comparison reads requested without the broker: boot error = %v, want refusal naming DISPATCH_AGENT_SECRETS_URL", err)
	}
}

func TestGitHubComparisonReaderValidatesTheProjectedIdentityAtBoot(t *testing.T) {
	t.Parallel()
	header, rest, _ := strings.Cut(comparisonPodToken("example-reader"), ".")
	claims, _, _ := strings.Cut(rest, ".")
	const tokenFileSetting = "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
	for _, row := range []struct {
		name, service, setting, fileContents string
	}{
		{name: "malformed service", service: "bad/service", setting: "DISPATCH_GITHUB_READ_BROKER_SERVICE", fileContents: comparisonPodToken("example-reader")},
		{name: "missing projected file", service: comparisonTestService, setting: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"},
		{name: "malformed projection", service: comparisonTestService, setting: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", fileContents: "pod-hostname"},
		{name: "empty protected header", service: comparisonTestService, setting: tokenFileSetting, fileContents: "." + rest},
		{name: "undecodable protected header", service: comparisonTestService, setting: tokenFileSetting, fileContents: "!." + rest},
		{name: "non-object protected header", service: comparisonTestService, setting: tokenFileSetting, fileContents: base64.RawURLEncoding.EncodeToString([]byte("[]")) + "." + rest},
		{name: "invalid protected header JSON", service: comparisonTestService, setting: tokenFileSetting, fileContents: base64.RawURLEncoding.EncodeToString([]byte("{")) + "." + rest},
		{name: "undecodable signature", service: comparisonTestService, setting: tokenFileSetting, fileContents: header + "." + claims + ".!"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "projected-token")
			if row.fileContents != "" {
				path = writeFile(t, "projected-token", row.fileContents)
			}
			refusedWith(t, map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
				"DISPATCH_GITHUB_READ_REPOSITORY":           comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE":       row.service,
				"DISPATCH_AGENT_SECRETS_URL":                "http://127.0.0.1:1",
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": path,
			}, row.setting)
		})
	}
}

func TestGitHubComparisonReaderRefusesUnicodeRepositoryAliasAtBoot(t *testing.T) {
	t.Parallel()
	settings := map[string]string{
		"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
		"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
		"DISPATCH_AGENT_SECRETS_URL":                "http://127.0.0.1:1",
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "projected-token", comparisonPodToken("example-reader")),
	}
	t.Run("Unicode alias is refused", func(t *testing.T) {
		settings["DISPATCH_GITHUB_READ_REPOSITORY"] = "example/\u212ait"
		boot, err := resolveBootConfig(bootEnvironment(settings))
		if err == nil || !strings.Contains(err.Error(), "repository name") || boot.ResultsGitHubTokenSource != nil {
			t.Fatalf("Unicode repository alias: boot error = %v, reader configured = %v; want a repository-name refusal", err, boot.ResultsGitHubTokenSource != nil)
		}
	})
	t.Run("ASCII uppercase is accepted", func(t *testing.T) {
		settings["DISPATCH_GITHUB_READ_REPOSITORY"] = "EXAMPLE/KIT"
		boot, err := resolveBootConfig(bootEnvironment(settings))
		if err != nil || boot.ResultsGitHubTokenSource == nil {
			t.Fatalf("ASCII uppercase repository: boot error = %v, reader configured = %v; want a reader", err, boot.ResultsGitHubTokenSource != nil)
		}
	})
}

func TestGitHubComparisonReaderCollectsConfigProblemsWithUnrelatedSettings(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	broker := releaseNetworkRecorder(t, &calls, false)
	env := bootEnvironment(map[string]string{
		"DISPATCH_PORT":                             "not-a-port",
		"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
		"DISPATCH_GITHUB_READ_REPOSITORY":           "not-a-repository",
		"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
		"DISPATCH_AGENT_SECRETS_URL":                broker.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "projected-token", comparisonPodToken("example-reader")),
	})
	boot, _, problems := collectConfig(env, nil)
	var out, errOut bytes.Buffer
	if printConfigCheck(problems, &out, &errOut) || boot.ResultsGitHubTokenSource != nil {
		t.Fatalf("config check accepted refused settings or installed a reader:\n%s%s", &out, &errOut)
	}
	for _, want := range []string{"DISPATCH_PORT: invalid\n", "DISPATCH_GITHUB_READ_REPOSITORY: invalid\n"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("config check did not report %q:\n%s", want, &errOut)
		}
	}
	if boot, err := resolveBootConfig(env); boot.ResultsGitHubTokenSource != nil || err == nil || !strings.Contains(err.Error(), "DISPATCH_PORT") {
		t.Errorf("serving boot did not stop at the port refusal: %v", err)
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("config validation made %d broker connections, want none", got)
	}
}

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_GITHUB_READ_BROKER_PROFILE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_GITHUB_READ_REPOSITORY": "example/widgets"}, "DISPATCH_GITHUB_READ_BROKER_PROFILE")
	},
	"DISPATCH_GITHUB_READ_REPOSITORY": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_GITHUB_READ_BROKER_PROFILE": "EXAMPLE_GITHUB_READ"}, "DISPATCH_GITHUB_READ_REPOSITORY")
	},
	"DISPATCH_GITHUB_READ_BROKER_SERVICE": func(t *testing.T) {
		refusedWith(t, map[string]string{
			"DISPATCH_GITHUB_READ_BROKER_PROFILE": "EXAMPLE_GITHUB_READ",
			"DISPATCH_GITHUB_READ_REPOSITORY":     "example/widgets",
		}, "DISPATCH_GITHUB_READ_BROKER_SERVICE")
	},
})

func TestGitHubComparisonReaderIsOffWithoutSettings(t *testing.T) {
	t.Parallel()
	app, err := appContextFor(t, resolveWith(t, nil), routes.AppContextOptions{})
	if err != nil || app == nil {
		t.Fatalf("default configuration did not build an app: %v", err)
	}
	if app.GitHub() != nil || app.APIDeps().ResultsGitHub != nil {
		t.Fatal("GitHub reads are on without either credential")
	}
}
