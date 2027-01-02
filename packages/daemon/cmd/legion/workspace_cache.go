package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func newWorkspaceCacheCommand(stdout, stderr io.Writer, ws workspaceProcess) *cobra.Command {
	cmd := &cobra.Command{Use: "cache --repo <owner>/<repo> --root <dir> [--listen :8418] [--refresh 10m] [--backstop 1h]", Short: "serve a repository cache's bare clone, fetching it from GitHub on push notices, readers' tips and a backstop", Hidden: true, Args: clicmd.NoArguments}
	repo := cmd.Flags().String("repo", "", "repository as <owner>/<name> (required)")
	root := cmd.Flags().String("root", "", "the cache's own volume, where the bare clone lives (required)")
	listen := cmd.Flags().String("listen", fmt.Sprintf(":%d", repocache.Port), "the address the cache serves /healthz, /tar and /packs on")
	refresh := cmd.Flags().Duration("refresh", 10*time.Minute, "the least time between fetches from GitHub, and the most a reader may find the clone behind GitHub")
	backstop := cmd.Flags().Duration("backstop", repocache.DefaultBackstop, "the most time between fetches when no push notice or reader says GitHub moved")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		defer ws.logs(stderr)()
		return workspaceInitExit(cmd, workspaceCache(ctx, ws, *repo, *root, *listen, *refresh, *backstop, stdout, stderr), stderr)
	})
	return cmd
}

func workspaceCache(ctx context.Context, ws workspaceProcess, repo, root, listen string, refresh, backstop time.Duration, stdout, stderr io.Writer) error {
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
	if backstop <= 0 {
		return fmt.Errorf("--backstop must be positive (got %s)", backstop)
	}
	tokenFile, err := ws.secretFile(provisionTokenFileEnv)
	if err != nil {
		return err
	}
	bearerFile, err := ws.secretFile(repocache.CacheTokenFileEnv)
	if err != nil {
		return err
	}
	origin, err := workspace.GitOriginFrom(ws.lookup)
	if err != nil {
		return err
	}
	tools, err := ws.tools("git")
	if err != nil {
		return err
	}
	return repocache.Serve(ctx, repocache.Options{
		Repo: repository, Origin: origin, Root: root, TokenFile: tokenFile, CacheTokenFile: bearerFile, CredentialDir: ws.tempDir(), Refresh: refresh, Backstop: backstop, Listen: listen,
		Bucket:   ws.getenv(repocache.BucketEnv),
		Log:      func(line string) { fmt.Fprintln(stdout, "workspace-init cache: "+line) },
		Run:      ws.runner(programbound.Of(&commandBudget), tools),
		ErrorLog: log.New(stderr, "", log.LstdFlags),
	})
}
