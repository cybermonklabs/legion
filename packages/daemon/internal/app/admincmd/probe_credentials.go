package admincmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

func newProbeCredentialsCommand(stdout, stderr io.Writer, release string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "probe-credentials",
		Short: clicmd.ProbeCredentialsShort,
		Args:  clicmd.ConfigOnly,
	}
	path := cmd.Flags().String("config", clicmd.DefaultConfigPath, "path to legion.yaml")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		cfg, err := config.LoadForValidation(*path, nil)
		if err != nil {
			redact.PrintRefusal(stderr, "legion probe-credentials", err)
			return 1
		}
		log := slog.New(slog.NewJSONHandler(stderr, redact.HandlerOptions(&slog.HandlerOptions{Level: slog.LevelWarn})))
		report, err := daemon.ProbeCredentials(ctx, cfg, os.Getenv, release, log)
		if err != nil {
			redact.PrintRefusal(stderr, "legion probe-credentials", err)
			return 1
		}
		listener := strconv.Quote(report.ListenerSession)
		if report.ListenerSessionWithheld {
			listener = "withheld"
		}
		fmt.Fprintf(stdout, "probe-credentials: Dispatch credential=broker session=%q\n", report.DispatchSession)
		fmt.Fprintf(stdout, "probe-credentials: Envoy listener credential=broker session=%s\n", listener)
		return 0
	})
	return cmd
}
