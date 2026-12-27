package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func ghRepoGitConfigRefusal(ctx context.Context, env []string) error {
	args := []string{"config", "--show-origin", "--null", "--get-regexp", `^(http|credential)\.|^include\.path$|^includeif\..*\.path$|^extensions\.worktreeconfig$`}
	var stdout, stderr bytes.Buffer
	var err error
	if ghroute.IsCooperative(ctx) {
		cmd := exec.Command("git", args...)
		cmd.Env = append(slices.Clone(env), "LC_ALL=C")
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.WaitDelay = procgroup.WaitDelayNow()
		if err = ghroute.RunWaited(ctx, "the read of the repository's git configuration", cmd); errors.As(err, new(*ghroute.NotStarted)) {
			return err
		}
	} else {
		bounded, cancel := context.WithTimeout(ctx, programbound.Of(&ghroute.GitReadBound))
		defer cancel()
		cmd := exec.CommandContext(bounded, "git", args...)
		procgroup.Configure(cmd)
		cmd.Env = append(slices.Clone(env), "LC_ALL=C")
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err = cmd.Run()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return fmt.Errorf("cannot read the repository's git configuration: git exited, but something it started still held its output %s later, so what was read may be cut short, and gh's git would read it whole, so it sends nothing", procgroup.WaitDelayNow())
	}
	var exit *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return nil
	case errors.As(err, &exit) && exit.ExitCode() == 1 && stdout.Len() == 0:
		return nil
	case err != nil:
		return fmt.Errorf("cannot read the repository's git configuration (%v: %s), which gh's git would read, so it sends nothing", err, strings.TrimSpace(stderr.String()))
	}
	fields := strings.Split(strings.TrimSuffix(stdout.String(), "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		origin := fields[i]
		key, value, hasValue := strings.Cut(fields[i+1], "\n")
		if origin == "command line:" {
			continue
		}
		key = gitConfigKey(key)
		name := key[strings.LastIndex(key, ".")+1:]
		switch {
		case (strings.HasPrefix(key, "include.") || strings.HasPrefix(key, "includeif.")) && name == "path":
			return fmt.Errorf("the repository's git configuration (%s) sets %s, an include whose file, and whether git reads it, can change between this call's read and the git gh runs after it, so it sends nothing; unset it with `git config --unset-all %s`", origin, key, key)
		case key == "extensions.worktreeconfig" && gitConfigTrue(value, hasValue):
			return fmt.Errorf("the repository's git configuration (%s) sets %s, which gives each worktree a configuration of its own that a git gh runs in another worktree reads and this call does not, so it sends nothing; run gh from a directory in no git repository instead, with -R <owner>/<repo> (gh api: name it in the endpoint, repos/<owner>/<repo>/…). Unset it with `git config --unset-all %s` only if no worktree of the repository keeps settings in its config.worktree (`git -C <worktree> config --worktree --list` prints them): every worktree shares it, so unsetting it drops each one's, a sparse checkout's core.sparseCheckout among them", origin, key, key)
		case strings.HasPrefix(key, "http.") && name == "sslverify" && gitConfigTrue(value, hasValue):
		case strings.HasPrefix(key, "http.") && (strings.HasPrefix(name, "ssl") || strings.HasPrefix(name, "proxy")):
			return fmt.Errorf("the repository's git configuration (%s) sets %s, which would let the git gh runs send its token past a certificate check or to a proxy this call cannot see, so it sends nothing; unset it with `git config --unset-all %s`", origin, key, key)
		case strings.HasPrefix(key, "credential.") && name == "helper" && value != "" && value != workspace.GitHubCredentialHelper:
			return fmt.Errorf("the repository's git configuration (%s) sets %s to a helper other than `legion git-credential`, which git would hand the token gh's git gets, so it sends nothing; unset it with `git config --unset-all %s`", origin, key, key)
		}
	}
	return nil
}

func gitConfigTrue(value string, hasValue bool) bool {
	if !hasValue {
		return true
	}
	switch strings.ToLower(value) {
	case "true", "yes", "on":
		return true
	}
	n, err := strconv.Atoi(value)
	return err == nil && n != 0
}
