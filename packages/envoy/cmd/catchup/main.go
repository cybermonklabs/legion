// Command catchup is envoy-catchup, Envoy's catch-up service (internal/catchup): one replica of
// the NATS Services service that answers a session context's catch-up verbs, a Legion daemon's
// trusted read and the operator's replay, on the store account's connections under its storage and
// answering identities, with /healthz, /readyz and /metrics on its health port.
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

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const name = "envoy-catchup"

var testSettings func(environ []string, config *catchup.Config) error

func main() {
	// Register before the settings, the health listener or a NATS connection can hold the start.
	ctx, stop := serviceboot.SignalContext(context.Background())
	// The program's one read of its environment: catchup.ReadSettings takes the names of its table
	// from it, and no package of the program reads the environment itself.
	code := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the program on args and environ, writing its usage to stdout and its log lines to
// stderr, and answers its exit code: 2 when its arguments or settings are refused, before it
// listens or dials anything; 1 when its health port cannot be opened, the service refused to
// start, its health server failed, or its drain did not end within the table's drain limit; and 0
// after a drain that ended within it. parent's end begins the drain.
func run(parent context.Context, args, environ []string, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	// Dependencies that still log through the standard log package write JSON too.
	slog.SetDefault(logger)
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
		logger.Error("catch-up arguments refused", "error", "unexpected argument")
		return 2
	}
	values, err := catchup.ReadSettings(environ)
	if err != nil {
		logger.Error("catch-up settings refused", "error", err)
		return 2
	}
	config := serviceConfig(values, logger)
	if testSettings != nil {
		if err := testSettings(environ, &config); err != nil {
			logger.Error("catch-up test settings refused", "error", err)
			return 2
		}
		values = config.Settings
	}
	service, err := catchup.New(config)
	if err != nil {
		logger.Error("catch-up settings refused", "error", err)
		return 2
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(int(values.HealthPort))))
	if err != nil {
		logger.Error("catch-up health listen failed", "setting", catchup.HealthPortSetting, "error", err)
		return 1
	}
	health := &http.Server{Handler: service.Handler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	served := make(chan error, 1)
	go func() {
		if err := health.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			served <- err
		}
	}()
	logger.Info("catch-up started", "health_listen", listener.Addr().String())

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	started := make(chan error, 1)
	go func() { started <- service.Start(ctx) }()
	failed := false
	for {
		select {
		case err := <-started:
			if err == nil {
				// Start answers once, and a nil channel is never ready, so the loop waits on for the
				// stop or the health server's failure.
				started = nil
				continue
			}
			failed = ctx.Err() == nil
		case <-ctx.Done():
		case err := <-served:
			logger.Error("catch-up health server failed", "error", err)
			failed = true
		}
		break
	}
	cancel()
	// The drain: the service stops and answers the requests in flight, then the health server,
	// which reports the stop until it closes.
	if err := serviceboot.Run(ctx, values.DrainLimit, func(ctx context.Context) error {
		return errors.Join(service.Stop(ctx), health.Shutdown(ctx))
	}); err != nil {
		service.DiscardPendingRefunds()
		logger.Error("catch-up stop failed", "setting", catchup.DrainLimitSetting, "drain_limit", values.DrainLimit.String(), "error", err)
		return 1
	}
	logger.Info("catch-up stopped")
	if failed {
		return 1
	}
	return 0
}

// serviceConfig is the Config the program runs its service on: values, logger, and the program's
// reader of the sessions' verified transition history, unboundHistory.
func serviceConfig(values catchup.Values, logger *slog.Logger) catchup.Config {
	return catchup.Config{Settings: values, Logger: logger, ProfileHistory: unboundHistory{}}
}

// errNoHistoryReader is every answer of unboundHistory.
var errNoHistoryReader = errors.New("no reader of the verified transition chain is bound in this program")

// unboundHistory is the program's reader of a session's verified transition history while no
// verified current-profile lookup of the transition chain is bound to it: it answers every read
// failed, so the service answers every registration of a native session unavailable with a retry
// and admits none, never taking the session for one with no move from legacy to native.
type unboundHistory struct{}

func (unboundHistory) ReadProfile(context.Context, string) (catchup.ProfileReading, error) {
	return catchup.ProfileReading{}, errNoHistoryReader
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nServe Envoy's catch-up endpoints.\nThe program reads only these settings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range catchup.Settings() {
		required := ""
		if row.Required != "" {
			required = "; required " + row.Required
		}
		fmt.Fprintf(table, "  %s\t%s (%s; default: %s; %s%s)\n", row.Name, row.Description, row.Type, row.Default, row.RuleText, required)
	}
	_ = table.Flush()
}
