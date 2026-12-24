package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/stockgit"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// ReadRoleOverlay reads a role's file in a fresh private Git directory, not in any
// checkout. Even a pinned object is fetched from the configured repository.
func ReadRoleOverlay(ctx context.Context, run Runner, staging string, origin GitOrigin, repo ghrepo.Repository, base, role, token string) (string, error) {
	if base == "" {
		return "", nil
	}
	if strings.ContainsAny(role, "/\\") || role == "" || repo.IsZero() {
		return "", errors.New("an overlay needs a repository and a role file name")
	}
	env := slices.Concat(isolatedGitConfig, []string{"GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS="})
	git := slices.Concat(isolatedGit, []string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"})
	call := func(env []string, args ...string) (Result, error) {
		return RunChecked(ctx, run, slices.Concat(git, args), env, staging)
	}
	ref := base
	if !commitid.Valid(base) {
		ref = "refs/heads/" + strings.TrimPrefix(base, "refs/heads/")
		if _, err := call(env, "check-ref-format", ref); err != nil {
			return "", fmt.Errorf("invalid overlay base %q: %w", base, err)
		}
	}
	remote := stockgit.Remote{URL: origin.URL(repo), Token: token, CAFile: origin.CAFile}
	fetchEnv, err := remote.Env(env)
	if err != nil {
		return "", err
	}
	format, known := "", false
	if commitid.Valid(base) {
		format, known = objectFormatOf(base)
	} else {
		listed, err := call(fetchEnv, "ls-remote", remote.URL, ref)
		if err != nil {
			return "", fmt.Errorf("list overlay base %q: %w", base, err)
		}
		id, _, _ := strings.Cut(listed.Stdout, "\t")
		if format, known = objectFormatOf(id); !known {
			return "", fmt.Errorf("overlay base %q is not on the remote", base)
		}
	}
	if _, err := call(env, "init", "--bare", "--quiet", "--template=", "--object-format="+format, "."); err != nil {
		return "", err
	}
	if _, err := call(fetchEnv, remote.FetchArgs([]string{"--depth=1", "--no-tags", "--quiet"}, ref)...); err != nil {
		return "", fmt.Errorf("fetch overlay base %q: %w", base, err)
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
		return "", fmt.Errorf("%s at the overlay base is not a regular file", path)
	}
	object := id + ":" + path
	size, err := call(env, "cat-file", "-s", object)
	if err != nil {
		return "", err
	}
	length, err := strconv.ParseUint(strings.TrimSpace(size.Stdout), 10, 64)
	if err != nil || length > 64<<10 {
		return "", fmt.Errorf("%s at the overlay base exceeds 64 KiB", path)
	}
	text, err := call(env, "cat-file", "blob", object)
	return text.Stdout, err
}

func ReadDefaultBranch(ctx context.Context, run Runner, staging string, origin GitOrigin, repo ghrepo.Repository, token string) (string, error) {
	if repo.IsZero() {
		return "", errors.New("a default branch read needs a repository")
	}
	remote := stockgit.Remote{URL: origin.URL(repo), Token: token, CAFile: origin.CAFile}
	env, err := remote.Env(slices.Concat(isolatedGitConfig, []string{"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS="}))
	if err != nil {
		return "", err
	}
	listed, err := RunChecked(ctx, run, slices.Concat(isolatedGit, []string{"ls-remote", "--symref", remote.URL, "HEAD"}), env, staging)
	if err != nil {
		return "", fmt.Errorf("list the default branch of %s: %w", repo, err)
	}
	listing, err := parseRemoteListing(listed.Stdout)
	if err != nil {
		return "", err
	}
	branch, ok := strings.CutPrefix(listing.Head, "refs/heads/")
	if !ok || branch == "" {
		return "", fmt.Errorf("%s names no default branch", repo)
	}
	return branch, nil
}
