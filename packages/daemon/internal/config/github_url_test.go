package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// github_url takes one of the two bases on github.com, https or http, and a file that names none,
// or names GitHub's own URL however it is cased, resolves to GitHub's own base.
func TestGitHubURLTakesABase(t *testing.T) {
	for line, want := range map[string]workspace.GitHubBase{
		"":                                 {},
		"github_url: https://github.com\n": {},
		"github_url: HTTPS://GitHub.com\n": {},
		"github_url: http://github.com\n":  workspace.MustParseGitHubURL("http://github.com"),
		"github_url:\n":                    {},
	} {
		cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+line), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation with %q: %v", line, err)
		}
		if cfg.GitHubURL != want {
			t.Errorf("GitHubURL with %q = %s (zero: %t), want %s (zero: %t)", line, cfg.GitHubURL.URL(), cfg.GitHubURL.IsZero(), want.URL(), want.IsZero())
		}
	}
}

// A github_url that is no GitHub base is refused naming the key: an empty string, which the
// loader refuses rather than reading as GitHub's own base (readGitHubURL reads it through
// workspace.ParseGitHubURL), and a value that is no string. Every other refusal is
// ParseGitHubURL's, whose table is workspace's TestParseGitHubURLTakesABaseAndRefusesTheRest.
func TestGitHubURLRefuses(t *testing.T) {
	for value, want := range map[string]string{
		`""`:                   "github_url must be an absolute http or https URL, and its scheme is \"\"",
		"[https://github.com]": "github_url must be a string",
	} {
		_, err := LoadForValidation(writeConfigFile(t, minimalFile+"github_url: "+value+"\n"), noEnv)
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("github_url: %s refused with %v, want a refusal starting %q", value, err, want)
		}
	}
}
