package main

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxy"
)

// githubWriteChecker runs the same manifest-checked private-name scan and
// credential rules as Legion. Cipher's deployment, not the request, supplies
// the pinned Legion binary, checker bundle and private-name rules.
func githubWriteChecker() proxy.GitHubWriteCheck {
	// BROKER_GITHUB_WRITE_CHECK_LEGION: absolute path to the packaged Legion scanner executable.
	legion := os.Getenv("BROKER_GITHUB_WRITE_CHECK_LEGION")
	// PUBLIC_LEAK_CHECK: absolute path to the mounted checker entry point.
	check := os.Getenv("PUBLIC_LEAK_CHECK")
	// LEGION_LEAK_CHECKER_MANIFEST_SHA256: digest of the mounted checker manifest.
	manifest := os.Getenv("LEGION_LEAK_CHECKER_MANIFEST_SHA256")
	// LEGION_PRIVATE_NAME_RULES_FILE: absolute path to the mounted private-name rules file.
	rules := os.Getenv("LEGION_PRIVATE_NAME_RULES_FILE")
	if !filepath.IsAbs(legion) || !filepath.IsAbs(check) || !filepath.IsAbs(rules) || len(manifest) != 64 {
		return nil
	}
	if _, err := hex.DecodeString(manifest); err != nil {
		return nil
	}
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"PUBLIC_LEAK_CHECK=" + check,
		"LEGION_LEAK_CHECKER_MANIFEST_SHA256=" + manifest,
		"LEGION_PRIVATE_NAME_RULES_FILE=" + rules,
	}
	return func(ctx context.Context, write proxy.GitHubWrite) (bool, error) {
		for _, kind := range [...]string{"text", "credentials"} {
			cmd := exec.CommandContext(ctx, legion, "leak-check", kind, "GitHub API write")
			cmd.Env = env
			cmd.Stdin = strings.NewReader(write.Text)
			// The text checker can print matched text. Never retain either output.
			// SIGTERM lets Legion stop its own checker subprocess before exiting.
			cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
			cmd.WaitDelay = 2 * time.Second
			if err := cmd.Run(); err != nil {
				var exit *exec.ExitError
				if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 3 {
					return false, nil
				}
				return false, err
			}
		}
		return true, nil
	}
}
