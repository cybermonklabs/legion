package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/serviceboot"
	"github.com/nats-io/nats.go"
)

const name = "envoy-intake-receiver"

const stopGrace = 10 * time.Second

var eventMarkIntervalBuild string

func eventLineOptions() ([]eventline.Option, error) {
	if eventMarkIntervalBuild == "" {
		return nil, nil
	}
	every, err := time.ParseDuration(eventMarkIntervalBuild)
	if err != nil || every <= 0 {
		return nil, fmt.Errorf("main.eventMarkIntervalBuild=%q is no duration above zero", eventMarkIntervalBuild)
	}
	return []eventline.Option{eventline.MarkEvery(every)}, nil
}

var serveFailureBuild string

func failServeOnSIGUSR2(server *receiver.Server) {
	received := make(chan os.Signal, 1)
	signal.Notify(received, syscall.SIGUSR2)
	go func() {
		<-received
		server.CloseListener()
	}()
}

var (
	drainLimitBuild      string
	storeCheckBoundBuild string
	githubBoundBuild     string
)

func buildDuration(name, value string, otherwise time.Duration) time.Duration {
	if value == "" {
		return otherwise
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		panic(fmt.Sprintf("%s=%q is not a positive duration", name, value))
	}
	return d
}

func main() {
	os.Exit(serve(os.Args[1:], os.Environ(), os.Stdout, os.Stderr))
}

func serve(args, environ []string, stdout, stderr io.Writer) int {
	ctx, stop := serviceboot.SignalContext(context.Background())
	defer stop()
	return run(ctx, stopWindowOf(ctx), args, environ, stdout, stderr)
}

func stopWindowOf(signalled context.Context) *eventline.StopWindow {
	lines := &eventline.StopWindow{}
	lines.Watch(signalled, func(arrived time.Time) time.Time { return arrived.Add(stopGrace) })
	return lines
}

func run(parent context.Context, lines *eventline.StopWindow, args, environ []string, stdout, stderr io.Writer) int {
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
		logger.Error("receiver arguments refused", "error", "unexpected argument")
		return 2
	}
	values, err := receiver.ReadSettings(environ)
	if err != nil {
		logger.Error("receiver settings refused", "error", err)
		return 2
	}
	marks, err := eventLineOptions()
	if err != nil {
		logger.Error("receiver build setting refused", "error", err)
		return 2
	}
	registry := metrics.New()
	server := receiver.NewServer(values.Listen, values.MetricsListen, registry, logger, clock.Real())
	if err := server.Open(); err != nil {
		logger.Error("receiver listen failed", "error", err)
		return 1
	}
	if serveFailureBuild == "on" {
		failServeOnSIGUSR2(server)
	}
	replica, err := os.Hostname()
	if err != nil {
		logger.Warn("receiver lines name no replica: the host name is unreadable", "error", err)
	}
	eventline.Start(eventline.IntakeReceiver, replica, marks...)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	boot := make(chan error, 1)
	go func() { boot <- open(ctx, values, server, registry, logger) }()
	failed := false
	listenerFailed := func(err error) {
		logger.Error("receiver listener failed", "error", err)
		failed = true
		lines.Begin()
		cancel()
	}
	select {
	case err := <-boot:
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("receiver start failed", "error", err)
				failed = true
				lines.Begin()
			}
			cancel()
		}
		if err == nil {
			select {
			case <-ctx.Done():
			case err := <-server.Errors():
				listenerFailed(err)
			}
		}
	case <-ctx.Done():
	case err := <-server.Errors():
		listenerFailed(err)
	}
	err = serviceboot.Run(ctx, buildDuration("drainLimitBuild", drainLimitBuild, receiver.DrainLimit), server.Stop)
	if err != nil {
		logger.Error("receiver stop failed", "error", err)
	}
	lines.StopLog()
	if err != nil || failed {
		return 1
	}
	return 0
}

func dialOptions() []bus.DialOption {
	return []bus.DialOption{bus.WithInboxPrefix(bus.IntakeReceiverInbox), bus.WithRemoteNATSAuthorization(true), bus.WithConnectInBackground()}
}

func open(parent context.Context, values receiver.Values, server *receiver.Server, registry *metrics.Registry, logger *slog.Logger) error {
	conn, err := bus.Dial(name, values.NATSURLs, values.Lookup, dialOptions()...)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			conn.Close()
		}
	}()
	if err := awaitConnected(parent, conn); err != nil {
		return fmt.Errorf("NATS connection: %w", err)
	}
	flushCtx, cancelFlush := context.WithTimeout(parent, 2*time.Second)
	err = conn.FlushWithContext(flushCtx)
	cancelFlush()
	if err != nil {
		return fmt.Errorf("flush NATS connection: %w", err)
	}
	storeCheckBound := buildDuration("storeCheckBoundBuild", storeCheckBoundBuild, 7*time.Second)
	ctx, cancel := context.WithTimeout(parent, storeCheckBound)
	defer cancel()
	stopClose := context.AfterFunc(ctx, conn.Close)
	defer stopClose()
	js, err := bus.JetStreamOn(conn, nats.MaxWait(storeCheckBound))
	if err != nil {
		return err
	}
	server.Waiting("waiting for intake stores and processor durables")
	differences := registry.NewCounter(stores.DifferencesMetric, "Store settings that differ from the declared topology.")
	if err := stores.Check(ctx, js, stores.Receiver, logger, differences); err != nil {
		return err
	}
	store, err := receiver.NATSStore(js)
	if err != nil {
		return err
	}
	served, err := receiver.New(receiver.Config{GitHubSecret: values.GitHubSecret, SlackSecret: values.SlackSecret, Store: store, BodyBudget: values.BodyBudget, Logger: logger, Metrics: registry,
		GitHubBound: buildDuration("githubBoundBuild", githubBoundBuild, 0)})
	if err != nil {
		return err
	}
	if !stopClose() {
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !server.Ready(served.Handler(), served.RefusedByServer, conn.IsConnected, func() error {
		closed := conn.StatusChanged(nats.CLOSED)
		defer conn.RemoveStatusListener(closed)
		if conn.IsClosed() {
			return nats.ErrConnectionClosed
		}
		if err := conn.Drain(); err != nil {
			return err
		}
		<-closed
		return conn.LastError()
	}) {
		return context.Canceled
	}
	keep = true
	return nil
}

func awaitConnected(ctx context.Context, conn *nats.Conn) error {
	status := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer conn.RemoveStatusListener(status)
	for {
		switch conn.Status() {
		case nats.CONNECTED:
			return ctx.Err()
		case nats.CLOSED:
			return errors.Join(nats.ErrConnectionClosed, conn.LastError())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-status:
		}
	}
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nVerify and durably store GitHub and Slack webhooks.\nThe receiver reads only these settings and refuses other programs' settings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range receiver.Settings() {
		fmt.Fprintf(table, "  %s\t%s (default: %s; %s)\n", row.Name, row.Description, row.Default, row.RuleText)
	}
	_ = table.Flush()
}
