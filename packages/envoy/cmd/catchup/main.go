// Command catchup is envoy-catchup, one replica of Envoy's read service (internal/catchup).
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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/serviceboot"
)

const name = "envoy-catchup"

func main() {
	ctx, stop := serviceboot.SignalContext(context.Background())
	code := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(parent context.Context, args, environ []string, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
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
	listener, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(int(values.HealthPort))))
	if err != nil {
		logger.Error("catch-up health listen failed", "error", err)
		return 1
	}
	service := catchup.New(values, logger, clock.Real())
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	health := &http.Server{Handler: service.Handler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	defer health.Close()
	go func() {
		if err := health.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			cancel(fmt.Errorf("serve the health port: %w", err))
		}
	}()
	logger.Info("catch-up started", "health_listen", listener.Addr().String())
	err = service.Run(ctx)
	if parent.Err() == nil {
		err = errors.Join(context.Cause(ctx), err)
	}
	if err != nil {
		logger.Error("catch-up failed", "error", err)
		return 1
	}
	logger.Info("catch-up stopped")
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nWrite the presence of each session that sends a heartbeat, keep the list of what it follows, and say what mail is new.\nThe program reads only these settings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range catchup.Settings() {
		fmt.Fprintf(table, "  %s\t%s (default: %s; %s)\n", row.Name, row.Description, row.Default, row.RuleText)
	}
	_ = table.Flush()
}
