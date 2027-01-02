// Package app composes the Legion daemon and its operator-facing boot commands.
package app

import (
	"context"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/app/admincmd"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/versioninfo"
	"github.com/spf13/cobra"
)

var revision, release string

// Main runs the daemon command with the given arguments and streams.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	startLines.Watch(ctx, killAfterSIGTERM(ctx, stopGrace))
	return run(ctx, args, stdin, stdout, stderr)
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	name := "legiond"
	if filepath.Base(os.Args[0]) == "legion" {
		name = "legion"
	}
	root := clicmd.Root(name, stdin, stdout, stderr)
	startCmd := &cobra.Command{Use: "start", Short: "run the Legion daemon from legion.yaml in the foreground", Args: clicmd.ConfigOnly}
	startConfig := startCmd.Flags().String("config", clicmd.DefaultConfigPath, "path to legion.yaml")
	startCmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int { return start(ctx, *startConfig, redact.Writer(stderr)) })
	checkCmd := &cobra.Command{Use: "check", Short: "check legion.yaml without starting", Args: clicmd.ConfigOnly}
	checkConfigPath := checkCmd.Flags().String("config", clicmd.DefaultConfigPath, "path to legion.yaml")
	checkCmd.RunE = clicmd.Runs(func(context.Context, []string) int {
		return checkConfig(*checkConfigPath, stdout, redact.Writer(stderr))
	})
	configCmd := &cobra.Command{Use: "config"}
	configCmd.AddCommand(checkCmd)
	versionCmd := &cobra.Command{Use: "version", Args: cobra.NoArgs}
	versionCmd.Run = func(_ *cobra.Command, _ []string) {
		versioninfo.Version(stdout, "legiond", release, revision)
	}
	root.AddCommand(startCmd, configCmd, versionCmd)
	root.AddCommand(admincmd.Commands(stdout, stderr, revision)...)
	return clicmd.Execute(ctx, root, args)
}
