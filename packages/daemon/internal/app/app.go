// Package app composes the Legion daemon and its operator-facing boot commands.
package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/app/admincmd"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/versioninfo"
	"github.com/spf13/cobra"
)

var revision, release, piLegionVersion, piEnvoyVersion string

// Main runs the daemon command with the given arguments and streams.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if err := api.ContractRegistryError(); err != nil {
		_, _ = fmt.Fprintf(redact.Writer(stderr), "legiond: %v\n", err)
		return 1
	}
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
	contracts := versionCmd.Flags().Bool("contracts", false, "print this build's daemon API contract")
	contractRange := versionCmd.Flags().Bool("contract-range", false, "print the supported daemon API floor and current version as two integers")
	versionCmd.MarkFlagsMutuallyExclusive("contracts", "contract-range")
	versionCmd.Run = func(_ *cobra.Command, _ []string) {
		switch {
		case *contractRange:
			_, _ = fmt.Fprintln(stdout, api.DaemonAPIFloor(), api.DaemonAPIVersion())
		case *contracts:
			versioninfo.Contracts(stdout)
		default:
			versioninfo.Version(stdout, "legiond", release, revision, piLegionVersion, piEnvoyVersion)
		}
	}
	root.AddCommand(startCmd, configCmd, versionCmd)
	root.AddCommand(admincmd.Commands(stdout, stderr, revision)...)
	return clicmd.Execute(ctx, root, args)
}
