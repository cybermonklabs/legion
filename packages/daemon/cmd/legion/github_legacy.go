//go:build !legion_worker

package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

func registerLegacyGh(root *cobra.Command, stdout, stderr io.Writer) {
	root.AddCommand(passThrough("gh", "the standalone controller's wrapper: runs the real gh with the gh directory of the owner the command names (the controller runs it, never a person)", runGh, stdout, stderr))
}

func configurePrePushGitHub(options *leakguard.Options, url string, stderr io.Writer) (func(int), func(context.Context) (int, bool)) {
	role := envValue(options.Env, "LEGION_ROLE")
	if role != "" && (role != "controller" || envValue(options.Env, gitCredentialConfigDir) != "") {
		options.NoDirectGitHub = true
		return nil, nil
	}
	options.Env = ghRoutedEnviron(options.Env)
	env := clicmd.EnvironmentOf(options.Env)
	call := newGhCall(env, stderr)
	call.kind, call.command = ghKindPrePush, "leak-check pre-push"
	call.repository = leakguard.RepoFromURL(url)
	if readEnv := clicmd.EnvironmentOf(ghGuardReadEnviron(options.Env)); ghroute.CallerToken(readEnv) == "" {
		dir := env["GH_CONFIG_DIR"]
		owner, name, _ := strings.Cut(call.repository, "/")
		if call.repository != "" {
			if routed, err := ghroute.DirFor(env["LEGION_GH_OWNERS_DIR"], owner, name); err == nil {
				dir = routed
			}
		}
		call.owner = ghCallOwner(readEnv, dir, owner)
		call.appSlug = ghAppSlug(readEnv)
	}
	var guardTLS guardTLSTimeout
	options.GhRead = ghGuardRead(env, call.relays, call.guardRepository)
	options.OnCurl = call.curlRead(ghKindPrePush)
	options.OnVisibility = call.guardAnswered
	options.OnTLSTimeout = guardTLS.told
	return call.end, func(ctx context.Context) (int, bool) {
		return recordGuardTLSTimeout(ctx, guardTLS, stderr)
	}
}

func prepareGitForkRead(ctx context.Context, repo ghrepo.Repository, stderr io.Writer) gitForkSource {
	if _, worker := os.LookupEnv(gitCredentialConfigDir); worker {
		return gitForkSource{socketOnly: true}
	}
	call := ghForkReadRecord(ctx)
	var finish func(int)
	if call == nil {
		call = newGhCall(clicmd.EnvironmentOf(ghRoutedEnviron(os.Environ())), stderr)
		call.kind, call.command = ghKindCredential, "git-credential"
		finish = call.end
	}
	gitDir := call.env["GH_CONFIG_DIR"]
	observe := func(options *leakguard.Options) {
		call.repository, call.owner = repo.String(), ghCallOwner(call.env, gitDir, "")
		options.OnCurl = call.curlRead(ghKindCredential)
	}
	return gitForkSource{name: "GH_CONFIG_DIR", dir: gitDir, observe: observe, finish: finish}
}

func setLegacyGhDeadline(cmd *exec.Cmd, ctx context.Context) {
	deadline, _ := ctx.Deadline()
	cmd.Env = append(cmd.Environ(), ghDeadlineVar+"="+strconv.FormatInt(deadline.UnixMilli(), 10))
}
