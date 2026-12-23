package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/cli"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

func newProbeBootCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "probe-boot",
		Short: "run a Kubernetes daemon's cluster check and worker image probe from legion.yaml, with no workflow, and exit",
		Args:  configOnly,
	}
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to legion.yaml")
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int { return runProbeBoot(ctx, *configPath, stdout, stderr) })
	return cmd
}

func runProbeBoot(ctx context.Context, configPath string, stdout, stderr io.Writer) int {
	cfg, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		printRefusal(stderr, "legion probe-boot", err)
		return 1
	}
	cfg.Revision = revision
	log := slog.New(slog.NewJSONHandler(stderr, redact.HandlerOptions(nil)))
	report, err := daemon.ProbeBoot(ctx, cfg, os.Environ(), log)
	if err != nil {
		printRefusal(stderr, "legion probe-boot", err)
		return 1
	}
	fmt.Fprintf(stdout, "probe-boot: OK project=%s image=%s model-fallback=%s capacity-waits=%d\n",
		cfg.Project, cfg.Runtime.Kubernetes.Image, report.ModelFallback, report.CapacityWaits)
	return 0
}
