// Package app composes the Legion daemon and its operator-facing boot commands.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/versioninfo"
	"github.com/spf13/cobra"
)

var revision, release, piLegionVersion, piEnvoyVersion string

type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// Main runs the daemon command with the given arguments and streams.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if err := api.ContractRegistryError(); err != nil {
		_, _ = fmt.Fprintf(redact.Writer(stderr), "legiond: %v\n", err)
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	name := "legiond"
	if filepath.Base(os.Args[0]) == "legion" {
		name = "legion"
	}
	root := &cobra.Command{Use: name, SilenceUsage: true, SilenceErrors: true}
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(redact.Writer(stderr))
	root.SetArgs(args)
	configOnly := func(_ *cobra.Command, args []string) error {
		if len(args) != 0 {
			return usageError{fmt.Errorf("unexpected argument %q; name the configuration with --config <file>", args[0])}
		}
		return nil
	}
	startCmd := &cobra.Command{Use: "start", Short: "run the Legion daemon from legion.yaml in the foreground", Args: configOnly}
	startConfig := startCmd.Flags().String("config", "./legion.yaml", "path to legion.yaml")
	startCmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if code := start(cmd.Context(), *startConfig, redact.Writer(stderr)); code != 0 {
			return exitCode(code)
		}
		return nil
	}
	checkCmd := &cobra.Command{Use: "check", Short: "check legion.yaml without starting", Args: configOnly}
	checkConfigPath := checkCmd.Flags().String("config", "./legion.yaml", "path to legion.yaml")
	checkCmd.RunE = func(_ *cobra.Command, _ []string) error {
		if code := checkConfig(*checkConfigPath, stdout, redact.Writer(stderr)); code != 0 {
			return exitCode(code)
		}
		return nil
	}
	configCmd := &cobra.Command{Use: "config"}
	configCmd.AddCommand(checkCmd)
	versionCmd := &cobra.Command{Use: "version", Args: cobra.NoArgs}
	contracts := versionCmd.Flags().Bool("contracts", false, "print this build's daemon API contract")
	versionCmd.Run = func(_ *cobra.Command, _ []string) {
		if *contracts {
			versioninfo.Contracts(stdout)
		} else {
			versioninfo.Version(stdout, "legiond", release, revision, piLegionVersion, piEnvoyVersion)
		}
	}
	root.AddCommand(startCmd, configCmd, versionCmd)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	cmd, err := root.ExecuteContextC(ctx)
	var code exitCode
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.As(err, &usage):
		_, _ = fmt.Fprintf(root.ErrOrStderr(), "%s: %v\nRun '%s --help' for usage.\n", cmd.CommandPath(), usage.error, cmd.CommandPath())
		return 2
	default:
		_, _ = fmt.Fprintf(root.ErrOrStderr(), "%s: %v\n", cmd.CommandPath(), err)
		return 1
	}
}
