package admincmd

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
)

// probeCredentialsClock is the probe's clock: its broker client's time, and what it waits on before
// it runs a check again. Nil is the system's.
var probeCredentialsClock bootprobe.Clock

// newProbeCredentialsCommand runs daemon.CredentialProbe. Each line it writes is one of the
// probe's own (daemon.ProbeFault, daemon.CredentialProbeReport), built from facts of fixed sets:
// no text of an error, an answer or a library reaches stdout or stderr, and Go's process-wide
// loggers print nothing while the probe runs.
func newProbeCredentialsCommand(stdout, stderr io.Writer, release string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "probe-credentials",
		Short: clicmd.ProbeCredentialsShort,
		Args:  clicmd.ConfigOnly,
	}
	path := cmd.Flags().String("config", clicmd.DefaultConfigPath, "path to legion.yaml")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		defer quietProcessLogs()()
		probe := daemon.NewCredentialProbe(probeCredentialsClock, daemon.CredentialProbeBudget)
		stdout, stderr := probe.Printed(stdout), probe.Printed(stderr)
		cfg, err := config.LoadForValidation(*path, nil)
		if err != nil {
			unloaded := daemon.ProbeFault{Service: daemon.ServiceLegionConfig, Step: daemon.StepConfig, Kind: daemon.KindInvalid}
			if errors.As(err, new(*fs.PathError)) {
				unloaded.Kind = daemon.KindUnreadable
			}
			_ = unloaded.WriteRefusal(stderr)
			return 1
		}
		report, refused := probe.Run(ctx, cfg, os.Getenv, release, stderr)
		if refused != nil {
			_ = refused.WriteRefusal(stderr)
			return 1
		}
		_, _ = report.WriteTo(stdout)
		return 0
	})
	return cmd
}

// quietProcessLogs discards what Go's standard logger and slog's default logger are given, net/http's
// note of the bytes a service sends on an idle connection among them, and returns what restores them.
func quietProcessLogs() func() {
	writer, flags, logger := log.Writer(), log.Flags(), slog.Default()
	log.SetOutput(io.Discard)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	return func() {
		slog.SetDefault(logger)
		log.SetOutput(writer)
		log.SetFlags(flags)
	}
}
