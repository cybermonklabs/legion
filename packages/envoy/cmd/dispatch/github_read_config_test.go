package main

import (
	"bytes"
	"encoding/base64"
	"maps"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/githubtest"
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
	tokenFile := writeFile(t, "projected-token", comparisonPodToken("example-reader"))
	for _, row := range []struct {
		name, broker, repository, wantProblem string
		wantBroker                            judgmentState
	}{
		{"trusted broker beside invalid repository", "https://secrets.example", "not-a-repository", "DISPATCH_GITHUB_READ_REPOSITORY: invalid\n", judgmentAccepted},
		{"loopback broker beside invalid repository", broker.URL, "not-a-repository", "DISPATCH_GITHUB_READ_REPOSITORY: invalid\n", judgmentAccepted},
		{"unset broker beside invalid repository", "", "not-a-repository", "DISPATCH_GITHUB_READ_REPOSITORY: invalid\n", judgmentAccepted},
		{"unsafe broker for accepted reader", "http://remote.example", comparisonTestRepo, "DISPATCH_AGENT_SECRETS_URL: invalid\n", judgmentRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings := map[string]string{
				"DISPATCH_PORT":                             "not-a-port",
				"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
				"DISPATCH_GITHUB_READ_REPOSITORY":           row.repository,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenFile,
			}
			if row.broker != "" {
				settings["DISPATCH_AGENT_SECRETS_URL"] = row.broker
			}
			env := bootEnvironment(settings)
			boot, _, problems := collectConfigJudged(env, nil)
			if got := problems.judgments.valueStates["DISPATCH_AGENT_SECRETS_URL"]; got != row.wantBroker {
				t.Errorf("ordinary broker URL state = %v; want %v", got, row.wantBroker)
			}
			var out, errOut bytes.Buffer
			if printConfigCheck(problems.found, &out, &errOut) || boot.ResultsGitHubTokenSource != nil {
				t.Fatalf("config check accepted refused settings or installed a reader:\n%s%s", &out, &errOut)
			}
			for _, want := range []string{"DISPATCH_PORT: invalid\n", row.wantProblem} {
				if !strings.Contains(errOut.String(), want) {
					t.Errorf("config check did not report %q:\n%s", want, &errOut)
				}
			}
			if boot, err := resolveBootConfig(env); boot.ResultsGitHubTokenSource != nil || err == nil {
				t.Errorf("serving boot accepted refused settings or installed a reader: %v", err)
			}
		})
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("config validation made %d broker connections, want none", got)
	}
}

func TestGitHubComparisonReaderConfigCheckRefusesMixedCredentialModes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(home)
	var calls atomic.Int64
	upstream := releaseNetworkRecorder(t, &calls, false)
	tokenFile := writeFile(t, "projected-token", comparisonPodToken("example-reader"))
	_, pem := githubtest.Key(t)
	for _, row := range []struct {
		name, appID string
		app, reader bool
		want        map[string]string
	}{
		{name: "App only", app: true},
		{name: "reader only", reader: true},
		{name: "both modes", app: true, reader: true, want: map[string]string{"DISPATCH_APP_PEM_B64": "conflict"}},
		{name: "App refused before repair", app: true, reader: true, appID: "invalid-app-id",
			want: map[string]string{"DISPATCH_APP_ID": "invalid", "DISPATCH_APP_PEM_B64": "conflict"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings := map[string]string{"DISPATCH_GITHUB_API_BASE": upstream.URL, "XDG_CONFIG_HOME": home}
			if row.app {
				settings["DISPATCH_APP_CLIENT_ID"] = "Iv1.app-config-check"
				settings["DISPATCH_APP_PEM_B64"] = pem
				settings["DISPATCH_APP_ID"] = row.appID
			}
			if row.reader {
				settings["DISPATCH_GITHUB_READ_BROKER_PROFILE"] = comparisonTestProfile
				settings["DISPATCH_GITHUB_READ_REPOSITORY"] = comparisonTestRepo
				settings["DISPATCH_GITHUB_READ_BROKER_SERVICE"] = comparisonTestService
				settings["DISPATCH_AGENT_SECRETS_URL"] = upstream.URL
				settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = tokenFile
			}
			boot, _, problems := collectConfig(bootEnvironment(settings), nil)
			var out, errOut bytes.Buffer
			accepted := printConfigCheck(problems, &out, &errOut)
			if len(row.want) == 0 {
				if !accepted || len(problems) != 0 || out.String() != "config check: OK\n" || errOut.Len() != 0 {
					t.Errorf("config check did not accept the single mode: accepted=%v, stdout=%q, stderr=%q", accepted, &out, &errOut)
				}
				if (boot.ResultsGitHubTokenSource != nil) != row.reader {
					t.Error("configuration did not select the expected comparison reader")
				}
			} else {
				got := make(map[string]string, len(problems))
				for _, problem := range problems {
					got[problem.Name] = problem.Class
				}
				if accepted || out.Len() != 0 || !maps.Equal(got, row.want) {
					t.Errorf("config check: accepted=%v, stdout=%q, problems=%v, want %v", accepted, &out, got, row.want)
				}
			}
		})
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("config check made %d broker or GitHub connections, want none", got)
	}
}

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_GITHUB_READ_BROKER_PROFILE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_GITHUB_READ_REPOSITORY": "example/widgets"}, "DISPATCH_GITHUB_READ_BROKER_PROFILE")
	},
	"DISPATCH_GITHUB_READ_REPOSITORY": func(t *testing.T) {
		refusedWithProblems(t, map[string]string{"DISPATCH_GITHUB_READ_BROKER_PROFILE": "EXAMPLE_GITHUB_READ"}, map[string]string{
			"DISPATCH_GITHUB_READ_REPOSITORY":     "required",
			"DISPATCH_GITHUB_READ_BROKER_SERVICE": "required",
		})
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
