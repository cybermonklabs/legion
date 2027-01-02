package admincmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

func newProbeBootCommand(stdout, stderr io.Writer, revision string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "probe-boot",
		Short: clicmd.ProbeBootShort,
		Args:  clicmd.ConfigOnly,
	}
	configPath := cmd.Flags().String("config", clicmd.DefaultConfigPath, "path to legion.yaml")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		return runProbeBoot(ctx, *configPath, stdout, stderr, revision)
	})
	return cmd
}

func runProbeBoot(ctx context.Context, configPath string, stdout, stderr io.Writer, revision string) int {
	cfg, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		redact.PrintRefusal(stderr, "legion probe-boot", err)
		return 1
	}
	cfg.Revision = revision
	log := slog.New(slog.NewJSONHandler(stderr, redact.HandlerOptions(nil)))
	report, err := daemon.ProbeBoot(ctx, cfg, os.Environ(), log)
	if err != nil {
		redact.PrintRefusal(stderr, "legion probe-boot", err)
		return 1
	}
	fmt.Fprintf(stdout, "probe-boot: OK project=%s image=%s model-fallback=%s capacity-waits=%d\n",
		cfg.Project, cfg.Runtime.Kubernetes.Image, report.ModelFallback, report.CapacityWaits)
	return 0
}
