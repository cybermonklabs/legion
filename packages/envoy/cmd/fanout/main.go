// Command fanout is envoy-fanout, Envoy's production fan-out (internal/fanout/service): one replica,
// on one storage connection and one pinned connection as fan-out's storage user, with /healthz,
// /readyz and /metrics on its HTTP port. It reads its settings from one table
// (service.Settings) and nothing else of its environment, and drains on SIGINT or SIGTERM.
// With deploy-read as its first argument, it is the post-deploy read of a running stack
// (internal/fanout/deployread) instead.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/deployread"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const name = "envoy-fanout"

func main() {
	// Register before the settings, the HTTP listener or a NATS connection can hold the start.
	ctx, stop := serviceboot.SignalContext(context.Background())
	// The program's one read of its environment: service.ReadSettings takes the names of its table
	// from it, and no package of the program reads the environment itself.
	code := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the program on args and environ, writing its usage to stdout and its log lines to stderr,
// and answers its exit code: 2 when its arguments or settings are refused, before it listens or
// dials anything; 1 when its HTTP port cannot be opened, its NATS connection cannot be made, the
// service did not start, its arm stopped on its own, its HTTP server failed, or its drain did not
// end within the table's drain limit; and 0 after a drain that ended within it. parent's end begins
// the drain. With deploy-read as its first argument, it is the post-deploy read (deployread.Run) on
// the arguments after it, which dials fan-out's storage connection from the same settings table.
func run(parent context.Context, args, environ []string, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	// Dependencies that still log through the standard log package write JSON too.
	slog.SetDefault(logger)
	if len(args) > 0 && args[0] == "deploy-read" {
		return deployread.Run(parent, args[1:], stdout, stderr, func(ctx context.Context) (*nats.Conn, uint32, error) {
			values, err := service.ReadSettings(environ)
			if err != nil {
				return nil, 0, err
			}
			seed, err := service.ReadSeed(values)
			if err != nil {
				return nil, 0, err
			}
			conn, err := store.DialStorage(name+" deploy-read", values.NATSURLs, seed, logger)
			return conn, values.Partitions, err
		})
	}
	var flagOutput bytes.Buffer
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(&flagOutput)
	flags.Usage = func() { usage(flags.Output()) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = stdout.Write(flagOutput.Bytes())
			return 0
		}
		_, _ = stderr.Write(flagOutput.Bytes())
		return 2
	}
	if flags.NArg() != 0 {
		logger.Error("fan-out arguments refused", "error", "unexpected argument")
		return 2
	}
	values, err := service.ReadSettings(environ)
	if err != nil {
		logger.Error("fan-out settings refused", "error", err)
		return 2
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(int(values.HTTPPort))))
	if err != nil {
		logger.Error("fan-out HTTP listen failed", "setting", service.HTTPPortSetting, "error", err)
		return 1
	}
	seed, err := service.ReadSeed(values)
	if err != nil {
		_ = listener.Close()
		logger.Error("fan-out connection failed", "setting", service.CredentialsFileSetting, "error", err)
		return 1
	}
	conn, err := store.DialStorage(name, values.NATSURLs, seed, logger)
	if err != nil {
		_ = listener.Close()
		logger.Error("fan-out connection failed", "setting", service.CredentialsFileSetting, "error", err)
		return 1
	}
	defer conn.Close()
	// The pinned connection stays until the service has drained, not only until its run ends.
	pinned := store.KeepPinnedClient(context.WithoutCancel(parent), name, values.NATSURLs, seed, logger)
	defer pinned.Close()
	svc, err := service.Run(conn, options(values, pinned, logger))
	if err != nil {
		_ = listener.Close()
		logger.Error("fan-out start failed", "error", err)
		return 1
	}
	server := &http.Server{Handler: svc.Handler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	served := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			served <- err
		}
	}()
	logger.Info("fan-out started", "http_listen", listener.Addr().String(), "holder", values.Holder, "partitions", values.Partitions)

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	failed := false
	select {
	case <-ctx.Done():
	case <-svc.Done():
		failed = true
	case err := <-served:
		logger.Error("fan-out HTTP server failed", "error", err)
		failed = true
	}
	cancel()
	// The drain: the service ends its owners, which commit and take their liveness out, then the
	// HTTP server, which reports the drain until it closes.
	if err := serviceboot.Run(ctx, values.DrainLimit, func(ctx context.Context) error {
		return errors.Join(svc.Drain(ctx), server.Shutdown(ctx))
	}); err != nil {
		logger.Error("fan-out stop failed", "setting", service.DrainLimitSetting, "drain_limit", values.DrainLimit.String(), "error", err)
		return 1
	}
	logger.Info("fan-out stopped")
	if failed {
		return 1
	}
	return 0
}

// options are the service's options of values: the replica's pinned connection and logger, and
// each of the spec's times at its constant.
func options(values service.Values, pinned *store.PinnedClient, logger *slog.Logger) service.Options {
	return service.Options{
		Settings:              values,
		Pinned:                pinned,
		HubGate:               bus.NewHubGate,
		Logger:                logger,
		CopyTTL:               store.CopyTTL,
		CheckpointEvery:       store.CheckpointEvery,
		LivenessEvery:         store.LivenessEvery,
		ContendEvery:          store.LivenessReadEvery,
		FenceRefreshEvery:     store.FenceRefreshEvery,
		AuthorityPassEvery:    store.AuthorityPassEvery,
		AuthorityRewriteEvery: protocol.AuthorityRewriteInterval,
		ReadinessEvery:        service.ReadinessEvery,
		AbsenceLimit:          protocol.AbsenceLimit,
		RetirementResendEvery: store.RetirementResolveEvery,
		WakeAfter:             protocol.WakeAfter,
	}
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nRun one replica of Envoy's fan-out.\nThe program reads only these settings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range service.Settings() {
		required := ""
		if row.Required != "" {
			required = "; required " + row.Required
		}
		fmt.Fprintf(table, "  %s\t%s (%s; default: %s; %s%s)\n", row.Name, row.Description, row.Type, row.Default, row.RuleText, required)
	}
	_ = table.Flush()
}
