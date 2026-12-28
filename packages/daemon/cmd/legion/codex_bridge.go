package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/codexbridge"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func newCodexBridgeCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "codex-bridge -- <codex app-server argv…>",
		Short:  "run a native Codex app server under worker-shim",
		Hidden: true,
	}
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int {
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
		defer stop()
		argv, err := afterDash(cmd, args)
		if err != nil {
			return clicmd.Refuse(cmd, "%v", err)
		}
		cfg, err := codexBridgeConfig(argv, os.Environ(), stderr)
		if err != nil {
			redact.PrintRefusal(stderr, "legion codex-bridge", err)
			return 2
		}
		cfg.Warn = func(message string) { _, _ = fmt.Fprintln(stderr, "legion codex-bridge:", message) }
		if err := codexbridge.Run(ctx, cfg, cmd.InOrStdin(), stdout); err != nil {
			if ctx.Err() == nil {
				redact.PrintRefusal(stderr, "legion codex-bridge", err)
				return 1
			}
			return 128 + int(syscall.SIGTERM)
		}
		return 0
	})
	return cmd
}

func codexBridgeConfig(argv, env []string, stderr io.Writer) (codexbridge.Config, error) {
	if len(argv) < 2 || !filepath.IsAbs(argv[0]) || argv[1] != "app-server" {
		return codexbridge.Config{}, errors.New("after -- supply an absolute Codex executable followed by app-server")
	}
	dir, err := os.Getwd()
	if err != nil {
		return codexbridge.Config{}, fmt.Errorf("read the worker's starting directory: %w", err)
	}
	cfg := codexbridge.Config{
		Argv: argv, Env: env, Dir: dir,
		ThreadFile:       shimwire.EnvValue(env, "LEGION_CODEX_THREAD_FILE"),
		ResumeMarker:     shimwire.EnvValue(env, "LEGION_CODEX_RESUME_MARKER"),
		ResumeThreadID:   shimwire.EnvValue(env, "LEGION_CODEX_RESUME_THREAD_ID"),
		ResumeTranscript: shimwire.EnvValue(env, "LEGION_CODEX_RESUME_TRANSCRIPT"),
		Marketplace:      shimwire.EnvValue(env, "LEGION_CODEX_MARKETPLACE"),
	}
	gatewayPath := shimwire.EnvValue(env, runtime.CodexShellGatewayVariable)
	if gatewayPath != "" {
		home := shimwire.EnvValue(env, runtime.CodexHomeVariable)
		bootToken := shimwire.EnvValue(env, "LEGION_BOOT_TOKEN_FILE")
		cfg.ShellArgs = func(privateDir, dispatchDir string) ([]string, error) {
			return runtime.CodexShellPolicy(home, privateDir, bootToken, gatewayPath, dispatchDir)
		}
	}
	entry := shimwire.EnvValue(env, "LEGION_CODEX_ROLE_ENTRY")
	if role := shimwire.EnvValue(env, "LEGION_ROLE"); role != "" {
		if role != "implementer" {
			return codexbridge.Config{}, errors.New("the native Codex worker is available only for the implementer role")
		}
		if entry == "" || cfg.Marketplace == "" {
			return codexbridge.Config{}, errors.New("a Codex implementer requires LEGION_CODEX_ROLE_ENTRY and LEGION_CODEX_MARKETPLACE")
		}
		if gatewayPath == "" || shimwire.EnvValue(env, runtime.CodexBinaryVariable) != argv[0] {
			return codexbridge.Config{}, errors.New("a Codex implementer requires the managed app-server executable and shell protection")
		}
		cfg.RequireDispatchPolicy = true
	}
	if entry != "" {
		bun := shimwire.EnvValue(env, "LEGION_CODEX_BUN")
		if !filepath.IsAbs(bun) || !filepath.IsAbs(entry) {
			return codexbridge.Config{}, errors.New("LEGION_CODEX_BUN and LEGION_CODEX_ROLE_ENTRY must be absolute")
		}
		cfg.Register = func(ctx context.Context, nativeEnv []string) error {
			cmd := exec.CommandContext(ctx, bun, runtime.CodexRoleArgs(entry, "register")...)
			cmd.Env, cmd.Dir = nativeEnv, dir
			return cmd.Run()
		}
		cfg.Lifecycle = func(ctx context.Context, nativeEnv []string) (io.WriteCloser, error) {
			return startCodexLifecycle(ctx, nativeEnv, dir, bun, entry, argv[0], stderr)
		}
	}
	return cfg, nil
}
