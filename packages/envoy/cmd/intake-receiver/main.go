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
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const name = "envoy-intake-receiver"

const stopGrace = 10 * time.Second

const publishDiagnosticDrain = 100 * time.Millisecond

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
	drainLimitBuild  string
	githubBoundBuild string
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
	signal.Ignore(syscall.SIGPIPE)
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
	publishLogger, stopPublishLog := publishDiagnosticLogger(stdout, registry)
	publishers := make(chan *receiver.Receiver, 1)
	go func() { boot <- open(ctx, values, server, registry, logger, publishLogger, publishers) }()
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
	drain, endDrain := context.WithTimeout(context.Background(), publishDiagnosticDrain)
	if err == nil {
		select {
		case served := <-publishers:
			served.WaitForPublishDiagnostics(drain)
		default:
		}
	}
	stopPublishLog(drain)
	endDrain()
	if err != nil {
		logger.Error("receiver stop failed", "error", err)
	}
	lines.StopLog()
	if err != nil || failed {
		return 1
	}
	return 0
}

type publishDiagnosticQueue struct {
	mu      sync.Mutex
	closed  bool
	lines   chan []byte
	dropped *metrics.Counter
}

func (q *publishDiagnosticQueue) Write(line []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		select {
		case q.lines <- bytes.Clone(line):
			return len(line), nil
		default:
		}
	}
	q.dropped.Inc()
	return len(line), nil
}

func publishDiagnosticLogger(stdout io.Writer, registry *metrics.Registry) (*slog.Logger, func(context.Context)) {
	dropped := registry.NewCounter("envoy_intake_publish_diagnostics_dropped_total",
		"Pub/Sub publish diagnostic lines dropped when the stdout queue is full or closed.")
	dropped.Declare()
	q := &publishDiagnosticQueue{lines: make(chan []byte, 64), dropped: dropped}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for line := range q.lines {
			_, _ = stdout.Write(line)
		}
	}()
	stop := func(ctx context.Context) {
		q.mu.Lock()
		if !q.closed {
			q.closed = true
			close(q.lines)
		}
		q.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return slog.New(slog.NewJSONHandler(q, nil)), stop
}

func open(ctx context.Context, values receiver.Values, server *receiver.Server, registry *metrics.Registry, logger, publishLogger *slog.Logger, publishers chan<- *receiver.Receiver) error {
	ci, err := queue.Open(ctx, values.QueueCI)
	if err != nil {
		return fmt.Errorf("open CI intake queue: %w", err)
	}
	var other queue.Queue
	closeQueues := func() error {
		return errors.Join(closeQueue(other), closeQueue(ci))
	}
	keep := false
	defer func() {
		if !keep {
			_ = closeQueues()
		}
	}()
	other, err = queue.Open(ctx, values.QueueOther)
	if err != nil {
		return fmt.Errorf("open other intake queue: %w", err)
	}
	served, err := receiver.New(receiver.Config{
		GitHubSecret: values.GitHubSecret, SlackSecret: values.SlackSecret,
		CI: ci, Other: other, BodyBudget: values.BodyBudget, Logger: logger, Metrics: registry,
		GitHubBound:   buildDuration("githubBoundBuild", githubBoundBuild, 0),
		PublishLogger: publishLogger,
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	publishers <- served
	if !server.Ready(served.Handler(), served.RefusedByServer, closeQueues) {
		return context.Canceled
	}
	keep = true
	return nil
}

func closeQueue(q queue.Queue) error {
	if closer, ok := q.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nVerify and durably store GitHub and Slack webhooks.\nThe receiver reads only these settings and refuses other programs' settings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range receiver.Settings() {
		fmt.Fprintf(table, "  %s\t%s (default: %s; %s)\n", row.Name, row.Description, row.Default, row.RuleText)
	}
	_ = table.Flush()
}
