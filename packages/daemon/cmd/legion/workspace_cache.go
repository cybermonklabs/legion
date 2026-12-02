package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func newWorkspaceCacheCommand(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	cmd := &cobra.Command{Use: "cache --repo <owner>/<repo> --root <dir> [--listen :8418] [--refresh 10m] [--github-url <base>]", Short: "serve a repository cache's bare clone, fetching it from GitHub on a schedule", Hidden: true, Args: noArguments}
	repo := cmd.Flags().String("repo", "", "repository as <owner>/<name> (required)")
	root := cmd.Flags().String("root", "", "the cache's own volume, where the bare clone lives (required)")
	listen := cmd.Flags().String("listen", fmt.Sprintf(":%d", repocache.Port), "the address the cache serves /healthz, /tar and /packs on")
	refresh := cmd.Flags().Duration("refresh", 10*time.Minute, "how long between fetches from GitHub")
	githubURL := cmd.Flags().String(strings.TrimPrefix(workspace.GitHubURLFlag, "--"), "", "the GitHub base the cache fetches from, the daemon's github_url (empty is "+workspace.DefaultGitHubURL+")")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		defer ws.logs(stderr)()
		return workspaceInitExit(cmd, workspaceCache(ctx, ws, *repo, *root, *listen, *githubURL, *refresh, stdout, stderr), stderr)
	})
	return cmd
}

// workspaceCache is a cache pod's one process (repocache.Serve): it reads --repo before anything
// else, then checks the rest of its input — the root, the refresh, the GitHub base (--github-url),
// the provisioning token, the bearer token its clients present (LEGION_REPOSITORY_CACHE_TOKEN_FILE),
// git on PATH — before it listens, runs git or touches its root, so a refusal leaves the volume as
// it was. It runs until its context ends, each log line on stdout, and its HTTP server's errors on
// stderr, which passes the URL rule (newRoot). What it reads of its process it reads from ws, except
// the variables that Google's clients read from the process's own environment when the cache opens
// its bucket, such as STORAGE_EMULATOR_HOST (repocache's openBucketAt) and GCE_METADATA_HOST (the
// metadata client).
//
// Where LEGION_REPOSITORY_CACHE_BUCKET (repocache.BucketEnv) is set and not empty, the cache keeps
// its packs in the Cloud Storage bucket it names and answers /packs too; unset or empty, it serves
// /tar alone and sends Google nothing. The bucket is no input this command checks: Serve opens it
// at its first sync, and a bucket that cannot be opened or written is logged there, the cache
// serving /tar and /healthz all the same.
func workspaceCache(ctx context.Context, ws workspaceProcess, repo, root, listen, githubURL string, refresh time.Duration, stdout, stderr io.Writer) error {
	repository, err := ghrepo.Parse("--repo", repo)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(root) {
		return fmt.Errorf("--root must be an absolute path (got %q)", root)
	}
	if refresh <= 0 {
		return fmt.Errorf("--refresh must be positive (got %s)", refresh)
	}
	base, err := workspace.ParseOptionalGitHubURL(workspace.GitHubURLFlag, githubURL)
	if err != nil {
		return err
	}
	tokenFile, err := ws.secretFile(provisionTokenFileEnv)
	if err != nil {
		return err
	}
	bearerFile, err := ws.secretFile(repocache.CacheTokenFileEnv)
	if err != nil {
		return err
	}
	tools, err := ws.tools("git")
	if err != nil {
		return err
	}
	return repocache.Serve(ctx, repocache.Options{
		Repo: repository, GitHubURL: base, Root: root, TokenFile: tokenFile, CacheTokenFile: bearerFile, CredentialDir: ws.tempDir(), Refresh: refresh, Listen: listen,
		Bucket:   ws.getenv(repocache.BucketEnv),
		Log:      func(line string) { fmt.Fprintln(stdout, "workspace-init cache: "+line) },
		Run:      ws.runner(programbound.Of(&commandBudget), tools),
		ErrorLog: log.New(stderr, "", log.LstdFlags),
	})
}
