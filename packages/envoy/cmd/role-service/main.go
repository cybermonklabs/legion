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
	"text/tabwriter"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const (
	name       = "envoy-role-service"
	drainLimit = 10 * time.Second
)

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
		logger.Error("role service arguments refused", "error", "unexpected argument")
		return 2
	}

	values, err := server.ReadSettings(environ)
	if err != nil {
		logger.Error("role service settings refused", "error", err)
		return 2
	}

	registry := metrics.New()
	supervisor := server.New(server.Config{
		Values:  values,
		Logger:  logger,
		Metrics: registry,
		Clock:   clock.Real(),
	})

	listener, err := net.Listen("tcp", values.Listen)
	if err != nil {
		logger.Error("role service listen failed", "listen", values.Listen, "error", err)
		return 1
	}
	httpServer := &http.Server{
		Handler:           supervisor.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	httpDone := make(chan error, 1)
	go func() {
		serveErr := httpServer.Serve(listener)
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		httpDone <- serveErr
	}()

	supDone := make(chan struct{})
	var supervisorErr error
	go func() {
		supervisorErr = supervisor.Run(ctx)
		close(supDone)
	}()

	failed := false
	select {
	case <-ctx.Done():
	case err := <-httpDone:
		if err != nil {
			logger.Error("role service HTTP server failed", "error", err)
			failed = true
		}
		cancel()
	case <-supDone:
		if supervisorErr != nil && ctx.Err() == nil {
			logger.Error("role service supervisor failed", "error", supervisorErr)
			failed = true
		}
		cancel()
	}

	stopErr := serviceboot.Run(ctx, drainLimit, func(drainCtx context.Context) error {
		httpErr := httpServer.Shutdown(drainCtx)
		select {
		case <-supDone:
			return errors.Join(httpErr, supervisorErr)
		case <-drainCtx.Done():
			return errors.Join(httpErr, drainCtx.Err())
		}
	})
	if stopErr != nil {
		logger.Error("role service stop failed", "error", stopErr)
		return 1
	}
	if failed {
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nServe pre-first-lease Envoy role reads, sends and trusted listener completions.\nThe service reads only these settings and refuses static credentials, setup modes and emulators:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "SETTING\tDEFAULT\tRULE\tDESCRIPTION")
	for _, row := range server.Settings() {
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", row.Name, row.Default, row.RuleText, row.Description)
	}
	_ = table.Flush()
}
