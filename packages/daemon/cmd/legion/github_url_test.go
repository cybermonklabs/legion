package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// `legion git-credential get` answers the protocol and host of the GitHub base its role is told
// (workspace.GitHubURLVar), and https://github.com where it is told none, as it did before the
// base existed; a request for any other protocol or host answers nothing, naming why. A told value
// that is no base is read as GitHub's own, so a role's own value can change at most the scheme of
// github.com and never sends a token to another host.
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
		{name: "GitHub's own over https", protocol: "https", host: "github.com", stdout: answer},
		{name: "GitHub's own over http", protocol: "http", host: "github.com", stderrIn: `protocol "http" is not https`},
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
	const base = "http://github.com"
	told := gitConfigEnviron(sandbox.GitConfigPairs(base))
	caller := append([]string{"PATH=/usr/bin", workspace.GitHubURLVar + "=" + base}, told...)
	if got, want := gitConfigPairsOf(t, ghChildGitConfig(caller)), append(sandbox.GitConfigPairs(base), ghForcedGitConfig...); !slices.Equal(got, want) {
		t.Errorf("gh's git under %s reads %q, want %q", base, got, want)
	}
	// The pairs after the three credential ones are the same under every base.
	unscoped := append(sandbox.GitConfigPairs("")[3:], ghForcedGitConfig...)
	if got := gitConfigPairsOf(t, ghChildGitConfig(append([]string{"PATH=/usr/bin"}, told...))); !slices.Equal(got, unscoped) {
		t.Errorf("gh's git told no base reads the base's pairs as %q, want %q", got, unscoped)
	}
	env, err := withGitHubUseHTTPPath(ghChildEnviron(caller, nil))
	if err != nil {
		t.Fatal(err)
	}
	if envValue(env, workspace.GitHubURLVar) != base {
		t.Errorf("gh's environment holds %s=%q, want %s", workspace.GitHubURLVar, envValue(env, workspace.GitHubURLVar), base)
	}
	if pairs := gitConfigPairsOf(t, gitConfigBlock(env)); pairs[len(pairs)-1] != [2]string{"credential." + base + ".useHttpPath", "true"} {
		t.Errorf("gh's git reads %q last, want useHttpPath for %s", pairs[len(pairs)-1], base)
	}
	plain, err := withGitHubUseHTTPPath(ghChildEnviron([]string{"PATH=/usr/bin"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if pairs := gitConfigPairsOf(t, gitConfigBlock(plain)); pairs[len(pairs)-1] != [2]string{"credential.https://github.com.useHttpPath", "true"} {
		t.Errorf("gh's git told no base reads %q last, want useHttpPath for https://github.com", pairs[len(pairs)-1])
	}
	broken := []string{"PATH=/usr/bin", workspace.GitHubURLVar + "=http://evil.example"}
	if got, want := gitConfigPairsOf(t, ghChildGitConfig(append(broken, gitConfigEnviron(sandbox.GitConfigPairs(""))...))), append(sandbox.GitConfigPairs(""), ghForcedGitConfig...); !slices.Equal(got, want) {
		t.Errorf("gh's git told a value that is no base keeps %q, want GitHub's own pairs %q", got, want)
	}
	if pairs := gitConfigPairsOf(t, gitConfigBlock(mustUseHTTPPath(t, ghChildEnviron(broken, nil)))); pairs[len(pairs)-1] != [2]string{"credential.https://github.com.useHttpPath", "true"} {
		t.Errorf("gh's git told a value that is no base reads %q last, want useHttpPath for https://github.com", pairs[len(pairs)-1])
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
