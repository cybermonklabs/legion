// Command intake-receiver verifies and stores webhook deliveries, separately from
// the session listener and the private processor.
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
	"text/tabwriter"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const name = "envoy-intake-receiver"

const (
	// stopGrace is how long after its stop signal Cloud Run kills the receiver, two seconds past
	// the drain's limit (receiver.DrainLimit).
	stopGrace = 10 * time.Second
	// exitAfterLines is how long before stopGrace has passed since the stop began the Log's drain
	// ends (run), so the exit still comes before the kill.
	exitAfterLines = 500 * time.Millisecond
)

// eventMarkIntervalBuild is a test build's interval between the marks of the process's Log
// (eventline.MarkEvery), a duration, which the receiver's line test sets with -ldflags -X
// (cmd/intake-receiver/BUILD.bazel's intake_receiver_test_event_lines). It is empty in every other
// build, which keeps eventline's interval.
var eventMarkIntervalBuild string

// eventLineOptions is the options of the process's Log that the build's settings ask for, or why
// eventMarkIntervalBuild does not parse.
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
	// Here and not in main, so --help and a refused setting write nothing more; before open, so
	// each JetStream answer of the start has its line.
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
	select {
	case err := <-boot:
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("receiver start failed", "error", err)
				failed = true
			}
			cancel()
		}
		if err == nil {
			select {
			case <-ctx.Done():
			case err := <-server.Errors():
				logger.Error("receiver listener failed", "error", err)
				failed = true
				cancel()
			}
		}
	case <-ctx.Done():
	case err := <-server.Errors():
		logger.Error("receiver listener failed", "error", err)
		failed = true
		cancel()
	}
	// ctx is done, so the stop begins here. After a signal, the Log writes what it holds queued
	// until exitAfterLines before stopGrace from now, whether the drain ends in time or at its
	// limit, since writing the queue waits on no part of the drain: a standard error that takes
	// nothing holds the exit no later than that. An exit no signal began has no kill behind it,
	// and writes as long as eventline.Stop does.
	signalled := parent.Err() != nil
	linesBy := time.Now().Add(stopGrace - exitAfterLines)
	err = serviceboot.Run(ctx, buildDuration("drainLimitBuild", drainLimitBuild, receiver.DrainLimit), server.Stop)
	if err != nil {
		logger.Error("receiver stop failed", "error", err)
	}
	if signalled {
		eventline.StopBy(linesBy)
	} else {
		eventline.Stop()
	}
	if err != nil || failed {
		return 1
	}
	return 0
}

func open(parent context.Context, values receiver.Values, server *receiver.Server, registry *metrics.Registry, logger *slog.Logger) error {
	conn, err := bus.Dial(name, values.NATSURLs, values.Lookup, bus.WithInboxPrefix(bus.IntakeReceiverInbox), bus.WithRemoteNATSAuthorization(true), bus.WithConnectInBackground())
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
	js, err := conn.JetStream(nats.MaxWait(storeCheckBound))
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
