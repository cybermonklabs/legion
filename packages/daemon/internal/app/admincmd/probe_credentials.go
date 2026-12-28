package admincmd

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// probeCredentialsNow is the clock of the probe's broker client.
var probeCredentialsNow = time.Now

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
		probe := daemon.NewCredentialProbe(probeCredentialsNow)
		stdout, stderr := probe.Printed(stdout), probe.Printed(stderr)
		// Go's standard logger prints nothing while the probe runs: net/http writes to it the bytes
		// a service sends on an idle connection.
		defer log.SetOutput(log.Writer())
		log.SetOutput(io.Discard)
		logger := slog.New(slog.NewJSONHandler(stderr, redact.HandlerOptions(&slog.HandlerOptions{Level: slog.LevelWarn})))
		report, err := probe.Run(ctx, cfg, os.Getenv, release, logger)
		if err != nil {
			redact.PrintRefusal(stderr, "legion probe-credentials", err)
			return 1
		}
		fmt.Fprintf(stdout, "probe-credentials: Dispatch credential=broker session=%s\n", session(report.DispatchSession, report.DispatchSessionWithheld))
		fmt.Fprintf(stdout, "probe-credentials: Envoy listener credential=broker session=%s\n", session(report.ListenerSession, report.ListenerSessionWithheld))
		return 0
	})
	return cmd
}

// session is a session the probe returned as its result line prints it.
func session(name string, withheld bool) string {
	if withheld {
		return "withheld"
	}
	return strconv.Quote(name)
}
