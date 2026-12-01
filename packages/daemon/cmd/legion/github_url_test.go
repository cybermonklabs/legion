package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fakegithub"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// `legion git-credential get` answers the protocol and host of the GitHub base its role is told
// (workspace.GitHubURLVar); a request for any other protocol or host answers nothing, naming why. A
// told value that is no base is read as GitHub's own, so a role's own value can change at most the
// scheme of github.com and never sends a token to another host. A role told no base answers
// https://github.com alone, as TestGitCredentialAnswersFromTheOwnersDirectory holds.
func TestGitCredentialAnswersTheGitHubBaseItIsTold(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it sets the package variable gitCredentialStdin (runGitCredentialHere).
	root, defaultDir := gitCredentialBundle(t)
	t.Setenv("GH_CONFIG_DIR", defaultDir)
	t.Setenv("LEGION_GH_OWNERS_DIR", root)
	const answer = "username=x-access-token\npassword=ghs_acme_write\n"
	for _, tc := range []struct {
		name, base, protocol, host string
		stdout, stderrIn           string
	}{
		{name: "a base over its protocol", base: "http://github.com", protocol: "http", host: "github.com", stdout: answer},
		{name: "a base over another protocol", base: "http://github.com", protocol: "https", host: "github.com", stderrIn: `protocol "https" is not http`},
		{name: "a told value that is no base", base: "https://github.com/", protocol: "https", host: "github.com", stdout: answer},
		{name: "a told host other than github.com", base: "http://evil.example", protocol: "http", host: "evil.example", stderrIn: `protocol "http" is not https`},
		{name: "a told port", base: "http://github.com:8080", protocol: "http", host: "github.com:8080", stderrIn: `protocol "http" is not https`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(workspace.GitHubURLVar, tc.base)
			code, stdout, stderr := runGitCredentialHere(t, "protocol="+tc.protocol+"\nhost="+tc.host+"\npath=/acme/widgets.git\n\n", "get")
			if tc.stdout != "" {
				if code != 0 || stdout != tc.stdout || stderr != "" {
					t.Errorf("get = %d, stdout %q, stderr %q; want 0 and acme's token", code, stdout, stderr)
				}
				return
			}
			if code != 1 || stdout != "" || !strings.Contains(stderr, tc.stderrIn) {
				t.Errorf("get = %d, stdout %q, stderr %q; want 1, nothing, and a refusal naming %q", code, stdout, stderr, tc.stderrIn)
			}
		})
	}
}

// The git `legion gh` runs keeps a caller's git credential settings where they are the runtime's
// for the GitHub base the caller is told, and takes useHttpPath for that base; a caller told no
// base keeps GitHub's own and drops the base's three credential pairs, and a told value that is no
// base is read as GitHub's own. The base itself is handed on, for the git-credential gh's git
// runs.
func TestGhsGitFollowsTheGitHubBase(t *testing.T) {
	t.Parallel()
	base := workspace.MustParseGitHubURL("http://github.com")
	told := gitConfigEnviron(sandbox.GitConfigPairs(base))
	caller := append([]string{"PATH=/usr/bin", workspace.GitHubURLVar + "=" + base.URL()}, told...)
	if got, want := gitConfigPairsOf(t, ghChildGitConfig(caller)), append(sandbox.GitConfigPairs(base), ghForcedGitConfig...); !slices.Equal(got, want) {
		t.Errorf("gh's git under %s reads %q, want %q", base.URL(), got, want)
	}
	// The pairs after the three credential ones are the same under every base.
	unscoped := append(sandbox.GitConfigPairs(workspace.GitHubBase{})[3:], ghForcedGitConfig...)
	if got := gitConfigPairsOf(t, ghChildGitConfig(append([]string{"PATH=/usr/bin"}, told...))); !slices.Equal(got, unscoped) {
		t.Errorf("gh's git told no base reads the base's pairs as %q, want %q", got, unscoped)
	}
	env := mustUseHTTPPath(t, ghChildEnviron(caller, nil))
	if envValue(env, workspace.GitHubURLVar) != base.URL() {
		t.Errorf("gh's environment holds %s=%q, want %s", workspace.GitHubURLVar, envValue(env, workspace.GitHubURLVar), base.URL())
	}
	if pairs := gitConfigPairsOf(t, gitConfigBlock(env)); pairs[len(pairs)-1] != [2]string{"credential." + base.URL() + ".useHttpPath", "true"} {
		t.Errorf("gh's git reads %q last, want useHttpPath for %s", pairs[len(pairs)-1], base.URL())
	}
	plain := mustUseHTTPPath(t, ghChildEnviron([]string{"PATH=/usr/bin"}, nil))
	if pairs := gitConfigPairsOf(t, gitConfigBlock(plain)); pairs[len(pairs)-1] != [2]string{"credential.https://github.com.useHttpPath", "true"} {
		t.Errorf("gh's git told no base reads %q last, want useHttpPath for https://github.com", pairs[len(pairs)-1])
	}
	broken := []string{"PATH=/usr/bin", workspace.GitHubURLVar + "=http://evil.example"}
	if got, want := gitConfigPairsOf(t, ghChildGitConfig(append(broken, gitConfigEnviron(sandbox.GitConfigPairs(workspace.GitHubBase{}))...))), append(sandbox.GitConfigPairs(workspace.GitHubBase{}), ghForcedGitConfig...); !slices.Equal(got, want) {
		t.Errorf("gh's git told a value that is no base keeps %q, want GitHub's own pairs %q", got, want)
	}
	if pairs := gitConfigPairsOf(t, gitConfigBlock(mustUseHTTPPath(t, ghChildEnviron(broken, nil)))); pairs[len(pairs)-1] != [2]string{"credential.https://github.com.useHttpPath", "true"} {
		t.Errorf("gh's git told a value that is no base reads %q last, want useHttpPath for https://github.com", pairs[len(pairs)-1])
	}
}

// Under http://github.com, the git `legion gh` hands gh clones the URL gh 2.98.0's `repo clone`
// builds from the API's answer whatever the base, https://github.com/<owner>/<repo> (cli/cli
// pkg/cmd/repo/clone/clone.go, internal/ghrepo/repo.go, internal/ghinstance/host.go), at the base:
// the role's pairs take https://github.com/ to http://github.com/ (sandbox.GitConfigPairs), and
// ghChildGitConfig keeps that pair, so git asks `legion git-credential`, here a stand-in first on
// PATH that records each request and answers the repository's token, for protocol http, host
// github.com and the repository's path, and clones the private repository from the fake GitHub's
// plain-HTTP listener. Nothing reaches GitHub over https: that proxy refuses every connection.
func TestGhsGitClonesAGitHubHTTPSURLAtTheHTTPBase(t *testing.T) {
	t.Parallel()
	base := workspace.MustParseGitHubURL("http://github.com")
	github := fakegithub.Start(t, fakegithub.Options{PlainHTTP: true})
	repo := github.NewRepository(t, "acme", "widgets", false)
	const token = "ghs_acme_widgets_read"
	github.Grant(token, false)
	asked := filepath.Join(t.TempDir(), "asked")
	bin := t.TempDir()
	legion := `#!/bin/sh
[ "$1 $2" = "git-credential get" ] || exit 0
request=$(cat)
printf '%s\n--\n' "$request" >>'` + asked + `'
printf '%s\n' "$request" | grep -qx 'protocol=http' || exit 0
printf '%s\n' "$request" | grep -qx 'host=github.com' || exit 0
printf '%s\n' "$request" | grep -qx 'path=acme/widgets' || exit 0
printf 'username=x-access-token\npassword=%s\n' '` + token + `'
`
	if err := execfile.Write(filepath.Join(bin, "legion"), []byte(legion), 0o700); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the clone runs a real git: %v", err)
	}
	caller := append([]string{
		"PATH=" + bin + ":" + filepath.Dir(git) + ":/usr/bin:/bin", "HOME=" + t.TempDir(), "GIT_TERMINAL_PROMPT=0",
		workspace.GitHubURLVar + "=" + base.URL(),
		"http_proxy=http://" + github.PlainAddr(), "https_proxy=http://" + testport.Refused(t), "no_proxy=", "NO_PROXY=",
	}, gitConfigEnviron(sandbox.GitConfigPairs(base))...)
	clone := filepath.Join(t.TempDir(), "widgets")
	cmd := exec.Command(git, "clone", "--quiet", repo.URL(), clone)
	cmd.Dir = t.TempDir()
	cmd.Env = mustUseHTTPPath(t, ghChildEnviron(caller, nil))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git clone %s under %s, with the environment `legion gh` hands gh: %v\n%s", repo.URL(), base.URL(), err, out)
	}
	requests, err := os.ReadFile(asked)
	if err != nil || !strings.Contains(string(requests), "protocol=http\nhost=github.com\npath=acme/widgets\n") || strings.Contains(string(requests), "protocol=https") {
		t.Errorf("legion git-credential was asked %q (%v), want protocol http, host github.com and path acme/widgets, and never https", requests, err)
	}
	if !slices.Contains(github.Requests(), "POST github.com/acme/widgets/git-upload-pack -> 200") {
		t.Errorf("the fake GitHub answered %q, want the clone's pack request at github.com", github.Requests())
	}
}

func mustUseHTTPPath(t *testing.T, env []string) []string {
	t.Helper()
	out, err := withGitHubUseHTTPPath(env)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// gitConfigBlock is the GIT_CONFIG_COUNT, GIT_CONFIG_KEY_<n> and GIT_CONFIG_VALUE_<n> entries of
// env, the block gitConfigPairsOf reads.
func gitConfigBlock(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(pair string) bool {
		return !strings.HasPrefix(pair, "GIT_CONFIG_") ||
			strings.HasPrefix(pair, "GIT_CONFIG_GLOBAL=") || strings.HasPrefix(pair, "GIT_CONFIG_NOSYSTEM=")
	})
}

// `workspace-init provision` and `cache` take the GitHub base as --github-url and refuse one that
// is no base, naming the flag and why, before either touches its volume or reads its token.
func TestWorkspaceInitRefusesAGitHubURLThatIsNoBase(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		args   []string
		code   int
		stderr string
	}{
		"provision": {
			args: []string{"provision", "--issue", "LEGION-1", "--repo", "acme/widgets", "--default-branch", "main", "--root", "/legion",
				"--credential-helper", workspace.GitHubCredentialHelper, "--github-url", "https://github.com/"},
			code: workspace.InitExitOutsideVolume, stderr: "--github-url ends in a slash",
		},
		"cache": {
			args: []string{"cache", "--repo", "acme/widgets", "--root", "/cache", "--github-url", "ftp://github.com"},
			code: 1, stderr: `--github-url must be an absolute http or https URL, and its scheme is "ftp"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), append([]string{"legion", "workspace-init"}, tc.args...), &stdout, &stderr)
			if code != tc.code || !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("workspace-init %s = %d, stdout %q, stderr %q; want %d naming %q", name, code, stdout.String(), stderr.String(), tc.code, tc.stderr)
			}
		})
	}
}
