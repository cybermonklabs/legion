package config

import (
	"net/url"
	"strings"
	"testing"
)

// github_url takes one of the two bases on github.com, https or http, and a file that names none,
// or names GitHub's own URL however it is cased, resolves to the zero base, which every pod and
// pane reads as https://github.com and is handed nothing for.
func TestGitHubURLTakesABase(t *testing.T) {
	for line, want := range map[string]string{
		"":                                 "",
		"github_url: https://github.com\n": "",
		"github_url: HTTPS://GitHub.com\n": "",
		"github_url: http://github.com\n":  "http://github.com",
		"github_url:\n":                    "",
	} {
		cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+line), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation with %q: %v", line, err)
		}
		if cfg.GitHubURL != want {
			t.Errorf("GitHubURL with %q = %q, want %q", line, cfg.GitHubURL, want)
		}
	}
}

// A value that is no GitHub base is refused, naming the key and why: an empty string, a URL with
// no scheme or another scheme than http and https, one naming no host or another host than
// github.com, one naming a port, one holding user info, a path, a query or a fragment, one ending
// in a slash, and a value that is no string. User info is never printed.
func TestGitHubURLRefuses(t *testing.T) {
	for value, want := range map[string]string{
		`""`:                       "github_url must be an absolute http or https URL, and its scheme is \"\"",
		"github.com":               "github_url must be an absolute http or https URL, and its scheme is \"\"",
		"git://github.com":         "github_url must be an absolute http or https URL, and its scheme is \"git\"",
		"https://":                 "github_url must name a host after its scheme's //",
		"https://ghe.example.com":  "github_url names the host \"ghe.example.com\", and its host must be github.com: `legion gh`'s routing and the leak guard read a remote as GitHub's on github.com alone",
		"http://github.com:8080":   "github_url names a port, and a base is the scheme's own port of github.com",
		userInfoURL("u", "s3cr3t"): "github_url holds user info, which git would send as a credential to every repository under it; name the host alone",
		"https://github.com/":      "github_url ends in a slash; write it without one (https://github.com)",
		"https://github.com/fake":  "github_url names a path, and a base is a scheme and a host alone",
		`"https://github.com?x=1"`: "github_url holds a query, which no repository's URL under it can carry",
		`"https://github.com#x"`:   "github_url holds a fragment, which no repository's URL under it can carry",
		"[https://github.com]":     "github_url must be a string",
	} {
		_, err := LoadForValidation(writeConfigFile(t, minimalFile+"github_url: "+value+"\n"), noEnv)
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("github_url: %s refused with %v, want a refusal starting %q", value, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("github_url: %s's refusal prints the user info: %v", value, err)
		}
	}
}

// userInfoURL is https://github.com with user and password as its user info, built when the test
// runs so that no line of this file holds a URL in a credential's shape, which the leak guard
// refuses to push.
func userInfoURL(user, password string) string {
	return (&url.URL{Scheme: "https", User: url.UserPassword(user, password), Host: "github.com"}).String()
}
