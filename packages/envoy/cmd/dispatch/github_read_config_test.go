package main

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestBrokerGitHubReaderRefusesAWindowOutsideItsRepository(t *testing.T) {
	t.Parallel()
	for _, repos := range []string{"example/other", comparisonTestRepo + ",example/other"} {
		t.Run(repos, func(t *testing.T) {
			refusedWith(t, map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
				"DISPATCH_GITHUB_READ_REPOSITORY":           comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
				"DISPATCH_AGENT_SECRETS_URL":                "http://127.0.0.1:1",
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "projected-token", comparisonPodToken("example-reader")),
				"DISPATCH_MERGE_WINDOW_REPOS":               repos,
				"DISPATCH_MERGE_WINDOW_WORKER_URL":          "http://127.0.0.1:2",
			}, "DISPATCH_MERGE_WINDOW_REPOS")
		})
	}
}

func TestBrokerGitHubWindowRequiresADistinctContentsProfile(t *testing.T) {
	t.Parallel()
	const setting = "DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE"
	for _, profile := range []string{"", comparisonTestProfile} {
		t.Run("profile="+profile, func(t *testing.T) {
			refusedWith(t, map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
				"DISPATCH_GITHUB_READ_REPOSITORY":           comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
				"DISPATCH_AGENT_SECRETS_URL":                "http://127.0.0.1:1",
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "projected-token", comparisonPodToken("example-reader")),
				"DISPATCH_MERGE_WINDOW_REPOS":               comparisonTestRepo,
				"DISPATCH_MERGE_WINDOW_WORKER_URL":          "http://127.0.0.1:2",
				setting:                                     profile,
			}, setting)
		})
	}
}

func brokerWindowSettings(peer, tokenFile, contentsProfile string) map[string]string {
	return map[string]string{
		"DISPATCH_GITHUB_API_BASE":                      peer,
		"DISPATCH_GITHUB_READ_BROKER_PROFILE":           comparisonTestProfile,
		"DISPATCH_GITHUB_READ_REPOSITORY":               comparisonTestRepo,
		"DISPATCH_GITHUB_READ_BROKER_SERVICE":           comparisonTestService,
		"DISPATCH_AGENT_SECRETS_URL":                    peer,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE":     tokenFile,
		"DISPATCH_SERVER_URL":                           peer,
		"DISPATCH_MERGE_WINDOW_REPOS":                   comparisonTestRepo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL":              peer,
		"DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE": contentsProfile,
	}
}

func TestBrokerGitHubWindowConfigCheckNamesEachIndependentRefusal(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	tokenFile := writeFile(t, "projected-token", comparisonPodToken("example-reader"))
	malformedTokenFile := writeFile(t, "malformed-projected-token", "pod-hostname")
	const contents, distinctProfile = "DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE", "EXAMPLE_GITHUB_CONTENTS"
	for _, row := range []struct {
		name, want, first, unset string
		settings                 map[string]string
	}{
		{
			name:     "merge bot on",
			settings: map[string]string{"DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=4"},
			want:     "DISPATCH_MERGE_BOT_MODES: invalid\n" + contents + ": invalid\n",
			first:    "DISPATCH_MERGE_BOT_MODES",
		},
		{
			name:     "CI gate on",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo},
			want:     "DISPATCH_MERGE_WINDOW_CI_GATE: invalid\n" + contents + ": invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_CI_GATE",
		},
		{
			name:     "window outside the reader's repository",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "example/other"},
			want:     contents + ": invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "reader's repository and service refused",
			settings: map[string]string{"DISPATCH_GITHUB_READ_REPOSITORY": "not-a-repository", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "bad/service"},
			want:     "DISPATCH_GITHUB_READ_BROKER_SERVICE: invalid\nDISPATCH_GITHUB_READ_REPOSITORY: invalid\n" + contents + ": invalid\n",
			first:    "DISPATCH_GITHUB_READ_REPOSITORY",
		},
		{
			name:     "missing broker beside equal Contents",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_URL": ""},
			want:     "DISPATCH_AGENT_SECRETS_URL: required\n" + contents + ": invalid\n",
			first:    contents,
		},
		{
			name:     "untrusted broker beside equal Contents",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_URL": "http://example.invalid"},
			want:     "DISPATCH_AGENT_SECRETS_URL: invalid\n" + contents + ": invalid\n",
			first:    contents,
		},
		{
			name:     "untrusted API beside equal Contents",
			settings: map[string]string{"DISPATCH_GITHUB_API_BASE": "http://example.invalid"},
			want:     "DISPATCH_GITHUB_API_BASE: invalid\n" + contents + ": invalid\n",
			first:    contents,
		},
		{
			name:     "malformed projection beside equal Contents",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": malformedTokenFile},
			want:     "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: invalid\n" + contents + ": invalid\n",
			first:    contents,
		},
		{
			name:     "refused broker address beside a malformed projection",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example/path", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": malformedTokenFile, contents: distinctProfile},
			want:     "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: invalid\nDISPATCH_AGENT_SECRETS_URL: invalid\n",
			first:    "DISPATCH_AGENT_SECRETS_URL",
		},
		{
			name:     "refused broker address beside no projection",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example/path", contents: distinctProfile},
			unset:    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
			want:     "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: required\nDISPATCH_AGENT_SECRETS_URL: invalid\n",
			first:    "DISPATCH_AGENT_SECRETS_URL",
		},
		{
			name:     "missing broker beside a malformed projection",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_URL": "", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": malformedTokenFile, contents: distinctProfile},
			want:     "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: invalid\nDISPATCH_AGENT_SECRETS_URL: required\n",
			first:    "DISPATCH_AGENT_SECRETS_URL",
		},
		{
			name:     "missing broker beside no projection",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_URL": "", contents: distinctProfile},
			unset:    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
			want:     "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: required\nDISPATCH_AGENT_SECRETS_URL: required\n",
			first:    "DISPATCH_AGENT_SECRETS_URL",
		},
		{
			name:     "no reader beside a refused broker address and no projection",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example/path", "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "", contents: ""},
			unset:    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
			want:     "DISPATCH_AGENT_SECRETS_URL: invalid\n",
			first:    "DISPATCH_AGENT_SECRETS_URL",
		},
		{
			name:     "no reader beside no broker and no projection",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_URL": "", "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "", contents: ""},
			unset:    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
		},
		{
			name:     "only a refused target beside an untrusted API",
			settings: map[string]string{"DISPATCH_GITHUB_API_BASE": "http://example.invalid", "DISPATCH_AGENT_SECRETS_URL": "", "DISPATCH_MERGE_WINDOW_REPOS": "", "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "not-a-repository", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "", contents: ""},
			unset:    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
			want:     "DISPATCH_GITHUB_READ_BROKER_PROFILE: required\nDISPATCH_GITHUB_READ_BROKER_SERVICE: required\nDISPATCH_GITHUB_READ_REPOSITORY: invalid\n",
			first:    "DISPATCH_GITHUB_READ_BROKER_PROFILE",
		},
		{
			name:     "only a refused target and service beside a malformed projection",
			settings: map[string]string{"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": malformedTokenFile, "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "not-a-repository", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "bad/service", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_BROKER_PROFILE: required\nDISPATCH_GITHUB_READ_BROKER_SERVICE: invalid\nDISPATCH_GITHUB_READ_REPOSITORY: invalid\n",
			first:    "DISPATCH_GITHUB_READ_BROKER_PROFILE",
		},
		{
			name:     "only a refused target beside a writing window",
			settings: map[string]string{"DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=4", "DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo, "DISPATCH_AGENT_SECRETS_URL": "", "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "not-a-repository", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "", contents: ""},
			unset:    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
			want:     "DISPATCH_GITHUB_READ_BROKER_PROFILE: required\nDISPATCH_GITHUB_READ_BROKER_SERVICE: required\nDISPATCH_GITHUB_READ_REPOSITORY: invalid\n",
			first:    "DISPATCH_GITHUB_READ_BROKER_PROFILE",
		},
		{
			name:     "only a refused target beside Contents without a window",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "", "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "not-a-repository", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_BROKER_PROFILE: required\nDISPATCH_GITHUB_READ_BROKER_SERVICE: required\nDISPATCH_GITHUB_READ_REPOSITORY: invalid\n" + contents + ": invalid\n",
			first:    "DISPATCH_GITHUB_READ_BROKER_PROFILE",
		},
		{
			name:     "only a refused target beside Contents with NATS disabled",
			settings: map[string]string{"DISPATCH_NATS_DISABLED": "1", "DISPATCH_MERGE_WINDOW_WORKER_URL": "", "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "not-a-repository", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_BROKER_PROFILE: required\nDISPATCH_GITHUB_READ_BROKER_SERVICE: required\nDISPATCH_GITHUB_READ_REPOSITORY: invalid\n" + contents + ": invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "malformed merge bot mode with distinct Contents",
			settings: map[string]string{"DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=bogus", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_MODES: invalid\n",
			first:    "DISPATCH_MERGE_BOT_MODES",
		},
		{
			name:     "malformed CI gate with distinct Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_CI_GATE": "widgets", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_CI_GATE: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_CI_GATE",
		},
		{
			name:     "refused window with distinct Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window hides CI gate",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo, contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_CI_GATE: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window hides enabled merge bot",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=4", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window leaves explicit off repairable",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=off", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "repaired window accepts explicit off",
			settings: map[string]string{"DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=off", contents: distinctProfile},
		},
		{
			name:     "repaired window still refuses CI gate",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo, contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_CI_GATE: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_CI_GATE",
		},
		{
			name:     "repaired window still refuses enabled merge bot",
			settings: map[string]string{"DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=4", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_MODES: invalid\n",
			first:    "DISPATCH_MERGE_BOT_MODES",
		},
		{
			name:     "removed window still refuses CI gate",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "", "DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo, contents: ""},
			want:     "DISPATCH_MERGE_WINDOW_CI_GATE: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_CI_GATE",
		},
		{
			name:     "removed window still refuses enabled merge bot",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=4", contents: ""},
			want:     "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid\nDISPATCH_MERGE_BOT_MODES: invalid\n",
			first:    "DISPATCH_MERGE_BOT_MODES",
		},
		{
			name:     "refused window hides foreign explicit off",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_MODES": "example/other=off", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window hides foreign queue cap",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "example/other=1", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window hides foreign group size",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_GROUP_SIZES": "example/other=4", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window hides foreign stacks",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_STACKS": "example/other", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_STACKS: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "scope refused window keeps foreign membership refusals",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "example/other", "DISPATCH_MERGE_BOT_MODES": "example/other=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "example/other=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": "example/other=4", "DISPATCH_MERGE_BOT_STACKS": "example/other", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid\nDISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_BOT_STACKS: invalid\nDISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "corrected cap leaves only refused window",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": comparisonTestRepo + "=1", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "corrected group size leaves only refused window",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=4", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "corrected stacks leave only refused window",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_STACKS": comparisonTestRepo, contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused target withholds foreign membership judgments",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_REPOSITORY": "invalid-target", "DISPATCH_MERGE_BOT_MODES": "example/other=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "example/other=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": "example/other=4", "DISPATCH_MERGE_BOT_STACKS": "example/other", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_REPOSITORY: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "absent target withholds foreign membership judgments",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_REPOSITORY": "", "DISPATCH_MERGE_BOT_MODES": "example/other=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "example/other=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": "example/other=4", "DISPATCH_MERGE_BOT_STACKS": "example/other", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_REPOSITORY: required\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused target still refuses read only incompatibilities",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_REPOSITORY": "invalid-target", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=print", "DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo, contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_REPOSITORY: invalid\nDISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_WINDOW_CI_GATE: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "absent target still refuses read only incompatibilities",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_REPOSITORY": "", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=print", "DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo, contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_REPOSITORY: required\nDISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_WINDOW_CI_GATE: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "no reader leaves refused list membership undecided",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "", "DISPATCH_MERGE_BOT_MODES": "example/other=print", "DISPATCH_MERGE_WINDOW_CI_GATE": "example/other", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "example/other=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": "example/other=4", "DISPATCH_MERGE_BOT_STACKS": "example/other", contents: ""},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused mode creates no missing size obligation",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=stage", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused mode creates no stage size limit",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=stage", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=44", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "permitted entries and approval remain repairable",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": comparisonTestRepo + "=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=4", "DISPATCH_MERGE_BOT_STACKS": comparisonTestRepo, "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", "DISPATCH_MERGE_WINDOW_WORKER_URL": "", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused list preserves own syntax refusals",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=bogus", "DISPATCH_MERGE_WINDOW_CI_GATE": "widgets", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": comparisonTestRepo + "=0", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=0", "DISPATCH_MERGE_BOT_STACKS": "widgets", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid\nDISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_BOT_STACKS: invalid\nDISPATCH_MERGE_WINDOW_CI_GATE: invalid\nDISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window and service with distinct Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "bad/service", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_BROKER_SERVICE: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window with equal Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets"},
			want:     contents + ": invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "refused window with empty Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", contents: ""},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "scope-refused window with empty Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "example/other", contents: ""},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "scope-refused window with distinct Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "example/other", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "scope repaired by removing window with empty Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "", contents: ""},
		},
		{
			name:     "scope repaired by allowing window with empty Contents",
			settings: map[string]string{contents: ""},
			want:     contents + ": required\n",
			first:    contents,
		},
		{
			name:     "absent window with distinct Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "", contents: distinctProfile},
			want:     contents + ": invalid\n",
			first:    contents,
		},
		{
			name:     "empty only dotted target refuses approval and Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_REPOSITORY": "example/.github", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", "DISPATCH_MERGE_WINDOW_WORKER_URL": "", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_CHECK: invalid\n" + contents + ": invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "empty only hyphen target refuses approval and Contents",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_REPOSITORY": "example/-widgets", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", "DISPATCH_MERGE_WINDOW_WORKER_URL": "", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_CHECK: invalid\n" + contents + ": invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "empty only target permits removed window",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "", "DISPATCH_GITHUB_READ_REPOSITORY": "example/.github", contents: ""},
		},
		{
			name:     "empty only NATS disabled refuses reader dependencies",
			settings: map[string]string{"DISPATCH_NATS_DISABLED": "1", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": comparisonTestRepo + "=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=44", "DISPATCH_MERGE_BOT_STACKS": comparisonTestRepo, "DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo, "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", "DISPATCH_MERGE_WINDOW_WORKER_URL": "", contents: distinctProfile},
			want:     "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid\nDISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_BOT_STACKS: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_CHECK: invalid\nDISPATCH_MERGE_WINDOW_CI_GATE: invalid\n" + contents + ": invalid\nDISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "empty only NATS disabled refuses dependencies without reader",
			settings: map[string]string{"DISPATCH_NATS_DISABLED": "1", "DISPATCH_GITHUB_READ_BROKER_PROFILE": "", "DISPATCH_GITHUB_READ_REPOSITORY": "", "DISPATCH_GITHUB_READ_BROKER_SERVICE": "", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": comparisonTestRepo + "=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=44", "DISPATCH_MERGE_BOT_STACKS": comparisonTestRepo, "DISPATCH_MERGE_WINDOW_CI_GATE": comparisonTestRepo, "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", "DISPATCH_MERGE_WINDOW_WORKER_URL": "", contents: ""},
			want:     "DISPATCH_MERGE_BOT_GROUP_SIZES: invalid\nDISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_BOT_STACKS: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_CHECK: invalid\nDISPATCH_MERGE_WINDOW_CI_GATE: invalid\nDISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "empty only NATS disabled keeps dependencies beside refused target",
			settings: map[string]string{"DISPATCH_NATS_DISABLED": "1", "DISPATCH_GITHUB_READ_REPOSITORY": "invalid-target", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": comparisonTestRepo + "=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=44", "DISPATCH_MERGE_BOT_STACKS": comparisonTestRepo, "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_REPOSITORY: invalid\nDISPATCH_MERGE_BOT_GROUP_SIZES: invalid\nDISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_BOT_STACKS: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_CHECK: invalid\n" + contents + ": invalid\nDISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "empty only NATS disabled keeps dependencies beside absent target",
			settings: map[string]string{"DISPATCH_NATS_DISABLED": "1", "DISPATCH_GITHUB_READ_REPOSITORY": "", "DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": comparisonTestRepo + "=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": comparisonTestRepo + "=44", "DISPATCH_MERGE_BOT_STACKS": comparisonTestRepo, "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_REPOSITORY: required\nDISPATCH_MERGE_BOT_GROUP_SIZES: invalid\nDISPATCH_MERGE_BOT_MODES: invalid\nDISPATCH_MERGE_BOT_STACKS: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: invalid\nDISPATCH_MERGE_WINDOW_APPROVAL_CHECK: invalid\n" + contents + ": invalid\nDISPATCH_MERGE_WINDOW_QUEUE_CAPS: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "empty only NATS disabled permits reader without window",
			settings: map[string]string{"DISPATCH_NATS_DISABLED": "1", "DISPATCH_MERGE_WINDOW_REPOS": "", contents: ""},
		},
		{
			name:     "empty only refused Unicode target withholds membership",
			settings: map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_REPOSITORY": "example/Kit", "DISPATCH_MERGE_BOT_MODES": "example/kit=off", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "example/kit=1", "DISPATCH_MERGE_BOT_GROUP_SIZES": "example/kit=44", "DISPATCH_MERGE_BOT_STACKS": "example/kit", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", contents: distinctProfile},
			want:     "DISPATCH_GITHUB_READ_REPOSITORY: invalid\nDISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "empty only restored NATS keeps normalized entries repairable",
			settings: map[string]string{"DISPATCH_NATS_DISABLED": "", "DISPATCH_MERGE_WINDOW_REPOS": "widgets", "DISPATCH_GITHUB_READ_REPOSITORY": " EXAMPLE/Widgets ", "DISPATCH_MERGE_BOT_MODES": " EXAMPLE/Widgets = off ", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": " EXAMPLE/Widgets = 1 ", "DISPATCH_MERGE_BOT_GROUP_SIZES": " EXAMPLE/Widgets = 44 ", "DISPATCH_MERGE_BOT_STACKS": " EXAMPLE/Widgets ", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", "DISPATCH_MERGE_WINDOW_WORKER_URL": "", contents: distinctProfile},
			want:     "DISPATCH_MERGE_WINDOW_REPOS: invalid\n",
			first:    "DISPATCH_MERGE_WINDOW_REPOS",
		},
		{
			name:     "empty only restored NATS permits corrected normalized window",
			settings: map[string]string{"DISPATCH_NATS_DISABLED": "", "DISPATCH_MERGE_WINDOW_REPOS": " EXAMPLE/Widgets ", "DISPATCH_GITHUB_READ_REPOSITORY": " EXAMPLE/Widgets ", "DISPATCH_MERGE_BOT_MODES": " EXAMPLE/Widgets = off ", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS": " EXAMPLE/Widgets = 1 ", "DISPATCH_MERGE_BOT_GROUP_SIZES": " EXAMPLE/Widgets = 44 ", "DISPATCH_MERGE_BOT_STACKS": " EXAMPLE/Widgets ", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approved", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "1", contents: distinctProfile},
		},
		{name: "every remedy applied", settings: map[string]string{contents: distinctProfile}},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings := brokerWindowSettings(peer.URL, tokenFile, comparisonTestProfile)
			settings["DATABASE_URL"] = "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch"
			maps.Copy(settings, row.settings)
			delete(settings, row.unset)
			code, out, errOut := runReleaseCommand(t, settings, "config", "check")
			boot, _, found := collectConfig(bootEnvironment(settings), nil)
			_, served := resolveBootConfig(bootEnvironment(settings))
			if row.want == "" {
				if code != 0 || out != "config check: OK\n" || errOut != "" {
					t.Errorf("config check: exit %d, stdout %q, stderr %q; want exit 0 and only the OK line", code, out, errOut)
				}
				if (boot.ResultsGitHubTokenSource != nil) != (settings["DISPATCH_GITHUB_READ_BROKER_PROFILE"] != "") || (boot.MergeWindowContentsTokens != nil) != (settings[contents] != "") || served != nil {
					t.Errorf("reader configured = %v, Contents reader configured = %v, serving boot error = %v; want the requested readers and a boot",
						boot.ResultsGitHubTokenSource != nil, boot.MergeWindowContentsTokens != nil, served)
				}
				return
			}
			if code != 1 || out != "" || errOut != row.want {
				t.Errorf("config check: exit %d, stdout %q, stderr %q; want exit 1, no stdout and the stderr %q", code, out, errOut, row.want)
			}
			if boot.ResultsGitHubTokenSource != nil || boot.MergeWindowContentsTokens != nil {
				t.Error("config collection configured a broker-backed reader from refused settings")
			}
			if row.first == "" {
				t.Fatal("the refusal row names no expected first setting")
			}
			var first error
			for _, problem := range found {
				if problem.Name == row.first {
					first = problem.err
					break
				}
			}
			if served == nil || first == nil || served.Error() != first.Error() {
				t.Fatalf("serving boot refused with %v; want the first refusal for %s, %v", served, row.first, first)
			}
			for _, private := range []string{comparisonTestProfile, distinctProfile, tokenFile, malformedTokenFile, "pod-hostname", "example.invalid", strings.TrimPrefix(peer.URL, "http://")} {
				if strings.Contains(out+errOut+served.Error(), private) {
					t.Errorf("config check or serving boot printed the private value %q", private)
				}
			}
		})
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("config check and boot made %d broker, GitHub, worker or database connections, want none", got)
	}
}

// The token file is a FIFO whose writer gets through only once a reader opens it, so the row with
// an accepted address shows that a read is seen.
func TestAServingBootReadsNoTokenFileBesideARefusedBrokerAddress(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, url, refused string
		reads              bool
	}{
		{name: "refused address", url: "https://broker.example/path", refused: "DISPATCH_AGENT_SECRETS_URL="},
		{name: "accepted address", url: "https://broker.example", refused: "configure the broker-backed GitHub comparison reader: ", reads: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fifo := filepath.Join(t.TempDir(), "projected-token.fifo")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatalf("mkfifo: %v", err)
			}
			opened, written := make(chan error, 1), make(chan struct{})
			go func() {
				defer close(written)
				f, err := os.OpenFile(fifo, os.O_WRONLY, 0)
				opened <- err
				if err == nil {
					_, _ = f.WriteString("pod-hostname")
					_ = f.Close()
				}
			}()
			t.Cleanup(func() {
				r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
				if err != nil {
					t.Errorf("open the FIFO to let its writer through: %v", err)
					return
				}
				testwait.ReceiveInCleanup(t, "the FIFO's writer to end", written)
				_ = r.Close()
			})
			booted := make(chan error, 1)
			go func() {
				_, err := resolveBootConfig(bootEnvironment(map[string]string{
					"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
					"DISPATCH_GITHUB_READ_REPOSITORY":           comparisonTestRepo,
					"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
					"DISPATCH_AGENT_SECRETS_URL":                row.url,
					"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": fifo,
				}))
				booted <- err
			}()
			err := testwait.Receive(t, "the serving boot to refuse the settings", booted)
			if err == nil || !strings.HasPrefix(err.Error(), row.refused) {
				t.Errorf("serving boot refused with %v, want the refusal that starts %q", err, row.refused)
			}
			select {
			case err := <-opened:
				if err != nil {
					t.Fatalf("open the FIFO to write: %v", err)
				}
				if !row.reads {
					t.Error("the serving boot read the token file after it refused the broker's address")
				}
			default:
				if row.reads {
					t.Error("the serving boot read no token file beside an accepted address")
				}
			}
		})
	}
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

func TestGitHubComparisonReaderConfigCheckRefusesMixedCredentialModes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(home)
	var calls atomic.Int64
	upstream := releaseNetworkRecorder(t, &calls, false)
	tokenFile := writeFile(t, "projected-token", comparisonPodToken("example-reader"))
	_, pem := githubtest.Key(t)
	for _, row := range []struct {
		name, appID, pem, wantProblem string
		app, reader                   bool
		settings                      map[string]string
	}{
		{name: "App only", app: true},
		{name: "reader only", reader: true},
		{name: "both modes", app: true, reader: true, wantProblem: "DISPATCH_GITHUB_READ_BROKER_PROFILE: conflict\n"},
		{name: "App ID refused", app: true, reader: true, appID: "invalid-app-id",
			wantProblem: "DISPATCH_APP_ID: invalid\nDISPATCH_GITHUB_READ_BROKER_PROFILE: conflict\n"},
		{name: "App key refused", app: true, reader: true, pem: "not a key", wantProblem: "DISPATCH_APP_PEM_B64: invalid\n"},
		{name: "both modes beside malformed merge bot mode", app: true, reader: true,
			settings:    map[string]string{"DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=bogus"},
			wantProblem: "DISPATCH_GITHUB_READ_BROKER_PROFILE: conflict\nDISPATCH_MERGE_BOT_MODES: invalid\n"},
		{name: "both modes beside malformed CI gate", app: true, reader: true,
			settings:    map[string]string{"DISPATCH_MERGE_WINDOW_CI_GATE": "widgets"},
			wantProblem: "DISPATCH_GITHUB_READ_BROKER_PROFILE: conflict\nDISPATCH_MERGE_WINDOW_CI_GATE: invalid\n"},
		{name: "reader only beside malformed mode", reader: true,
			settings:    map[string]string{"DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=bogus"},
			wantProblem: "DISPATCH_MERGE_BOT_MODES: invalid\n"},
		{name: "App ID refused beside malformed mode", app: true, reader: true, appID: "invalid-app-id",
			settings:    map[string]string{"DISPATCH_MERGE_BOT_MODES": comparisonTestRepo + "=bogus"},
			wantProblem: "DISPATCH_APP_ID: invalid\nDISPATCH_GITHUB_READ_BROKER_PROFILE: conflict\nDISPATCH_MERGE_BOT_MODES: invalid\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings := map[string]string{"DISPATCH_GITHUB_API_BASE": upstream.URL, "XDG_CONFIG_HOME": home}
			if row.app {
				settings["DISPATCH_APP_CLIENT_ID"] = "Iv1.app-config-check"
				settings["DISPATCH_APP_PEM_B64"] = cmp.Or(row.pem, pem)
				settings["DISPATCH_APP_ID"] = row.appID
			}
			if row.reader {
				maps.Copy(settings, brokerWindowSettings(upstream.URL, tokenFile, "EXAMPLE_GITHUB_CONTENTS"))
			}
			maps.Copy(settings, row.settings)
			boot, _, problems := collectConfig(bootEnvironment(settings), nil)
			var out, errOut bytes.Buffer
			accepted := printConfigCheck(problems, &out, &errOut)
			if row.wantProblem == "" {
				if !accepted || len(problems) != 0 || out.String() != "config check: OK\n" || errOut.Len() != 0 {
					t.Errorf("config check did not accept the single mode: accepted=%v, stdout=%q, stderr=%q", accepted, &out, &errOut)
				}
				if (boot.ResultsGitHubTokenSource != nil) != row.reader {
					t.Error("configuration did not select the expected comparison reader")
				}
			} else if accepted || out.Len() != 0 || errOut.String() != row.wantProblem {
				t.Errorf("config check: accepted=%v, problems=%d, stderr=%q, want the refusals %q", accepted, len(problems), &errOut, row.wantProblem)
			}
			if row.settings != nil && (boot.ResultsGitHubTokenSource != nil || boot.MergeWindowContentsTokens != nil) {
				t.Error("refused settings installed a broker-backed reader")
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
