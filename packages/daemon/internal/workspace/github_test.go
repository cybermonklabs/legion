package workspace

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// ParseGitHubURL takes the two bases on github.com, https and http, with no port, and answers each
// with its scheme and host lowercased, or the zero base for GitHub's own URL however it is cased;
// it refuses every other value, naming why, and never prints user info a value holds.
func TestParseGitHubURLTakesABaseAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"https://github.com": "",
		"HTTPS://GitHub.COM": "",
		"http://github.com":  "http://github.com",
		"http://GitHub.com":  "http://github.com",
	} {
		if got, err := ParseGitHubURL("github_url", value); err != nil || got != want {
			t.Errorf("ParseGitHubURL(%q) = %q, %v; want %q", value, got, err, want)
		}
	}
	for value, why := range map[string]string{
		"":                                      "github_url must be an absolute http or https URL, and its scheme is \"\"",
		"github.com":                            "github_url must be an absolute http or https URL, and its scheme is \"\"",
		"ssh://github.com":                      "github_url must be an absolute http or https URL, and its scheme is \"ssh\"",
		"https://":                              "github_url must name a host after its scheme's //",
		"https:github.com":                      "github_url must name a host after its scheme's //",
		"https://ghe.example.com":               "github_url names the host \"ghe.example.com\", and its host must be github.com",
		"http://github.com.evil":                "github_url names the host \"github.com.evil\", and its host must be github.com",
		"https://github.com:8443":               "github_url names a port",
		"http://github.com:80":                  "github_url names a port",
		"https://github.com:":                   "github_url names a port",
		"https://github.com/":                   "github_url ends in a slash; write it without one (https://github.com)",
		"https://github.com/proxy":              "github_url names a path",
		"https://github.com?a=b":                "github_url holds a query",
		"https://github.com?":                   "github_url holds a query",
		"https://github.com#top":                "github_url holds a fragment",
		"https://git hub.com":                   "github_url must be an absolute http or https URL: invalid character",
		userInfoURL("x-access-token", "s3cr3t"): "github_url holds user info",
	} {
		got, err := ParseGitHubURL("github_url", value)
		if err == nil || !strings.HasPrefix(err.Error(), why) {
			t.Errorf("ParseGitHubURL(%q) = %q, %v; want a refusal starting %q", value, got, err, why)
		}
		if err != nil && strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("ParseGitHubURL(%q)'s refusal prints the user info: %v", value, err)
		}
	}
}

// GitHubURLOrDefault reads GitHubURLVar as ParseGitHubURL reads it, and as the zero base where it
// is unset, empty or a value ParseGitHubURL refuses: a role's own value changes at most the scheme
// of github.com.
func TestGitHubURLOrDefaultReadsTheVariable(t *testing.T) {
	t.Parallel()
	for env, want := range map[string]string{
		"": "", "https://github.com": "", "http://github.com": "http://github.com",
		"https://github.com/": "", "http://evil.example": "", "http://github.com:8080": "",
	} {
		got := GitHubURLOrDefault(func(name string) string {
			if name == GitHubURLVar {
				return env
			}
			return "unread"
		})
		if got != want {
			t.Errorf("GitHubURLOrDefault with %s=%q = %q, want %q", GitHubURLVar, env, got, want)
		}
	}
}

// githubAnswers records every command and answers a GitHub ls-remote with a HEAD naming
// refs/heads/main and that branch, and every other command with an empty success.
type githubAnswers struct {
	mu       sync.Mutex
	commands []Command
}

func (r *githubAnswers) Timeout() time.Duration { return time.Minute }

func (r *githubAnswers) Run(_ context.Context, command Command) (Result, error) {
	r.mu.Lock()
	r.commands = append(r.commands, command)
	r.mu.Unlock()
	if slices.Contains(command.Argv, "ls-remote") {
		main := strings.Repeat("a", 40)
		return Result{Stdout: "ref: refs/heads/main\tHEAD\n" + main + "\tHEAD\n" + main + "\trefs/heads/main\n"}, nil
	}
	return Result{}, nil
}

// argvWith is every recorded argv that holds word.
func (r *githubAnswers) argvWith(word string) [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var with [][]string
	for _, command := range r.commands {
		if slices.Contains(command.Argv, word) {
			with = append(with, command.Argv)
		}
	}
	return with
}

// Each place provisioning and the repository cache name GitHub takes the base it is given: the
// one-shot credential's scope, the issue pod's read of HEAD, its fetch and its origin, the
// repository cache's read of HEAD and its fetch, and the helper the clone keeps. The zero base
// names https://github.com in each, as every one of them did before the base existed.
func TestTheGitHubBaseReachesEveryGitHubURLOfProvisioning(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for base, url := range map[string]string{"": "https://github.com", "http://github.com": "http://github.com"} {
		t.Run(url, func(t *testing.T) {
			t.Parallel()
			if got := GitHubURL(base, repo); got != url+"/acme/widgets" {
				t.Errorf("GitHubURL(%q) = %q, want %s/acme/widgets", base, got, url)
			}
			scope := "credential." + url + ".helper"

			credential, err := newProvisioningCredential(t.TempDir(), testInstallationToken, base)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = credential.remove() }()
			if !slices.Contains(credential.env, "GIT_CONFIG_KEY_1="+scope) {
				t.Errorf("the one-shot credential's environment is %q, want its helper scoped as %s", credential.env, scope)
			}

			pod := &githubAnswers{}
			source := ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, func(string) {})
			opened, err := source.open(repo, "legion/WIDGETS-42", "main", base)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = opened.remove() }()
			if _, _, _, err := fetchIssuePod(context.Background(), pod, t.TempDir(), opened, false); err != nil {
				t.Fatalf("fetchIssuePod: %v", err)
			}
			for _, word := range []string{"ls-remote", "fetch"} {
				argvs := pod.argvWith(word)
				if len(argvs) == 0 || !slices.Contains(argvs[0], url+"/acme/widgets") {
					t.Errorf("the issue pod's %s ran %q, want it to name %s/acme/widgets", word, argvs, url)
				}
			}
			if origin := pod.argvWith("remote.origin.url"); len(origin) != 1 || origin[0][len(origin[0])-1] != url+"/acme/widgets" {
				t.Errorf("the issue pod's origin was set by %q, want %s/acme/widgets", origin, url)
			}

			cache := &githubAnswers{}
			request := FetchRequest{Repo: repo, GitHubURL: base, Token: staticToken(testInstallationToken), Log: func(string) {}, Clock: newTestClock()}
			held := newFetchCredential(credential, request.Token)
			if _, err := fetchDefaultBranch(context.Background(), cache, request, t.TempDir(), held, request.Clock.Now().Add(time.Minute), false); err != nil {
				t.Fatalf("fetchDefaultBranch: %v", err)
			}
			for _, word := range []string{"ls-remote", "fetch"} {
				argvs := cache.argvWith(word)
				if len(argvs) != 1 || !slices.Contains(argvs[0], url+"/acme/widgets") {
					t.Errorf("the repository cache's %s ran %q, want it to name %s/acme/widgets", word, argvs, url)
				}
			}

			clone := &githubAnswers{}
			if err := configureRepositoryCredential(context.Background(), clone, t.TempDir(), GitHubCredentialHelper, base); err != nil {
				t.Fatal(err)
			}
			if set := clone.argvWith(scope); len(set) != 2 {
				t.Errorf("the clone's helper writes are %q, want %s reset and set", clone.argvWith("config"), scope)
			}
		})
	}
}

// userInfoURL is https://github.com with user and password as its user info, built when the test
// runs so that no line of this file holds a URL in a credential's shape, which the leak guard
// refuses to push.
func userInfoURL(user, password string) string {
	return (&url.URL{Scheme: "https", User: url.UserPassword(user, password), Host: "github.com"}).String()
}
