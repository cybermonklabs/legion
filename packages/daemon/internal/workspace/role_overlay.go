package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/stockgit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func ReadRoleOverlay(ctx context.Context, run Runner, staging string, origin GitOrigin, repo ghrepo.Repository, role, token string) (string, error) {
	if strings.ContainsAny(role, "/\\") || role == "" || repo.IsZero() {
		return "", errors.New("an overlay needs a repository and a role file name")
	}
	env := slices.Concat(isolatedGitConfig, []string{"GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS="})
	git := slices.Concat(isolatedGit, []string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"})
	call := func(env []string, args ...string) (Result, error) {
		return RunChecked(ctx, run, slices.Concat(git, args), env, staging)
	}
	if _, err := call(env, "init", "--bare", "--quiet", "--template=", "."); err != nil {
		return "", err
	}
	remote := stockgit.Remote{URL: origin.URL(repo), Token: token, CAFile: origin.CAFile}
	fetchEnv, err := remote.Env(env)
	if err != nil {
		return "", err
	}
	if _, err := call(fetchEnv, remote.FetchArgs([]string{"--depth=1", "--no-tags", "--quiet"}, "HEAD")...); err != nil {
		return "", fmt.Errorf("fetch the default branch of %s for its role overlay: %w", repo, err)
	}
	commit, err := call(env, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(commit.Stdout)
	path := ".legion/roles/" + role + ".md"
	entry, err := call(env, "ls-tree", "--full-tree", id, "--", path)
	if err != nil || entry.Stdout == "" {
		return "", err
	}
	if fields := strings.Fields(entry.Stdout); len(fields) < 4 || (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
		return "", fmt.Errorf("%s on the default branch is not a regular file", path)
	}
	object := id + ":" + path
	size, err := call(env, "cat-file", "-s", object)
	if err != nil {
		return "", err
	}
	length, err := strconv.ParseUint(strings.TrimSpace(size.Stdout), 10, 64)
	if err != nil || length > 64<<10 {
		return "", fmt.Errorf("%s on the default branch exceeds 64 KiB", path)
	}
	text, err := call(env, "cat-file", "blob", object)
	return text.Stdout, err
}
