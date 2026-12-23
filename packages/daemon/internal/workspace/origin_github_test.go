package workspace

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type fetchesAtLocalRemote struct {
	*recordingRunner
	urls []string
}

func (r fetchesAtLocalRemote) Run(ctx context.Context, command Command) (Result, error) {
	return r.recordingRunner.Run(ctx, reachLocalRemote(command, r.remote, r.urls))
}

func reachLocalRemote(command Command, remote string, urls []string) Command {
	if !slices.Contains(command.Argv, "fetch") && !slices.Contains(command.Argv, "ls-remote") {
		return command
	}
	count := 0
	for _, entry := range command.Env {
		if value, ok := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); ok {
			count, _ = strconv.Atoi(value)
		}
	}
	pairs := []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(count+len(urls))}
	for i, url := range urls {
		index := strconv.Itoa(count + i)
		pairs = append(pairs, "GIT_CONFIG_KEY_"+index+"=url.file://"+remote+".insteadOf", "GIT_CONFIG_VALUE_"+index+"="+url)
	}
	command.Env = merge(command.Env, pairs)
	return command
}

func remoteFetchURLs(t *testing.T, dir string) []string {
	t.Helper()
	output, code := gitConfigRead(t, dir, "remote", "-v")
	if code != 0 {
		t.Fatalf("git remote -v in %s exited %d: %s", dir, code, output)
	}
	var urls []string
	for _, line := range strings.Split(output, "\n") {
		if fields := strings.Fields(line); len(fields) >= 3 && fields[2] == "(fetch)" {
			urls = append(urls, fields[1])
		}
	}
	return urls
}

func requireGitHubRepository(t *testing.T, when, dir string, repository ghrepo.Repository) {
	t.Helper()
	want := GitHubURL(repository)
	urls := remoteFetchURLs(t, dir)
	found := false
	for _, url := range urls {
		switch {
		case strings.EqualFold(strings.TrimSuffix(url, ".git"), want):
			found = true
		case strings.HasPrefix(strings.ToLower(url), "https://github.com/"):
			t.Errorf("%s, gh in %s reads the GitHub remote %s, which is no URL of %s", when, dir, url, repository)
		}
	}
	if !found {
		t.Errorf("%s, no remote gh reads in %s is on GitHub (its fetch URLs are %q), so gh finds no repository for a command that names none; want one at %s", when, dir, urls, want)
	}
}

func remoteSettings(t *testing.T, dir string) string {
	t.Helper()
	output, code := gitConfigRead(t, dir, "config", "--local", "--get-regexp", `^(remote|url|http)\.`)
	if code != 0 && code != 1 {
		t.Fatalf("git config --get-regexp in %s exited %d: %s", dir, code, output)
	}
	return output
}

// An issue's workspace of a clone set for the deployment's git origin still names its repository
// on GitHub, where gh finds it: provisioning moves origin to the git origin, and gh, which reads
// only remotes on github.com, must still find the issue's repository in the workspace, for every
// command that names none. The clone takes the origin at its next provision, and a person's own
// remotes, one of them a GitHub remote of the repository, stay as the person set them. Removing the
// setting takes back what it wrote and nothing else: the clone's remote, url and http settings are
// again what they were before the origin was set, a person's remotes among them, and gh finds the
// repository as before.
func TestAWorkspaceUnderAGitOriginStillNamesItsGitHubRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		own  [][2]string
	}{
		{name: "a clone whose one remote is origin"},
		{name: "a clone holding a person's own remotes", own: [][2]string{
			{gitHubRemote, "https://github.com/acme/widgets"},
			{"mirror", "https://mirror.example.test/acme/widgets"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			request := provisionRequest(t)
			origin := GitOrigin{Base: "https://git.example.test/mirror", CAFile: newOriginAuthority(t).file}
			run := fetchesAtLocalRemote{recordingRunner: newLocalRunner(t), urls: []string{GitHubURL(request.Repo), origin.URL(request.Repo)}}
			working, err := Provision(context.Background(), run, request)
			if err != nil {
				t.Fatalf("provision from GitHub: %v", err)
			}
			runSetup(t, working.Clone, "git", "config", "remote.origin.url", GitHubURL(request.Repo))
			for _, remote := range tc.own {
				runSetup(t, working.Clone, "git", "remote", "add", remote[0], remote[1])
			}
			requireGitHubRepository(t, "before the origin is set", working.Dir, request.Repo)
			before := remoteSettings(t, working.Dir)

			request.Origin = origin
			if _, err := Provision(context.Background(), run, request); err != nil {
				t.Fatalf("provision under the git origin %s: %v", origin.Base, err)
			}
			requireGitHubRepository(t, "under the git origin", working.Dir, request.Repo)
			for _, remote := range tc.own {
				if got := strings.TrimSpace(runSetup(t, working.Clone, "git", "config", "remote."+remote[0]+".url")); got != remote[1] {
					t.Errorf("under the git origin the person's remote %s is at %q, want %q as they set it", remote[0], got, remote[1])
				}
			}

			request.Origin = GitOrigin{}
			if _, err := Provision(context.Background(), run, request); err != nil {
				t.Fatalf("provision with the setting removed: %v", err)
			}
			if after := remoteSettings(t, working.Dir); after != before {
				t.Errorf("with the setting removed the clone's remote, url and http settings are\n%s\nwant them as they were before it was set\n%s", after, before)
			}
			requireGitHubRepository(t, "with the setting removed", working.Dir, request.Repo)
		})
	}
}
