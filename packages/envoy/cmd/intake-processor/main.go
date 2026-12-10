// Command intake-processor is webhook intake's private processor, envoy-intake-processor
// (internal/intake/processor): it processes each stored delivery to its end, runs the CI fold and
// its summary loop, keeps the held records and reclaims the bodies no delivery names. It reads
// the settings processor.Settings lists, and nothing else of its environment.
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

// name is the binary's name, as its image holds it.
const name = "envoy-intake-processor"

func main() {
	// Register before settings, listeners or a NATS connection can hold boot.
	ctx, stop := serviceboot.SignalContext(context.Background())
	code := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the command: it prints its usage on --help, reads its settings from environ, serves its
// health, opens its stores and runs the processor until parent ends, and then stops it within
// processor.DrainLimit. It answers the process's exit code: 2 for a refused argument or setting,
// 1 for a start that failed or a stop past its limit.
func run(parent context.Context, args, environ []string, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	// Dependencies that still use the standard log package must emit JSON too.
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
		logger.Error("processor arguments refused", "error", fmt.Sprintf("unexpected argument %q", flags.Arg(0)))
		return 2
	}
	values, err := processor.ReadSettings(environ)
	if err != nil {
		logger.Error("processor settings refused", "error", err)
		return 2
	}
	registry := metrics.New()
	server := processor.NewServer(values.MetricsListen, registry, logger)
	if err := server.Open(); err != nil {
		logger.Error("processor listen failed", "error", err)
		return 1
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	boot := make(chan error, 1)
	ran := make(chan error, 1)
	go func() { boot <- open(ctx, values, server, registry, logger, stderr, ran) }()
	failed := false
	select {
	case err := <-boot:
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("processor start failed", "error", err)
				failed = true
			}
			cancel()
			break
		}
		select {
		case <-ctx.Done():
		case err := <-ran:
			logger.Error("processor stopped by itself", "error", err)
			failed = true
			cancel()
		case err := <-server.Errors():
			logger.Error("processor HTTP listener failed", "error", err)
			failed = true
			cancel()
		}
	case <-ctx.Done():
	case err := <-server.Errors():
		logger.Error("processor HTTP listener failed", "error", err)
		failed = true
		cancel()
	}
	// A stop past its limit exits at once, with no further wait on NATS.
	if err := serviceboot.Run(ctx, processor.DrainLimit, server.Stop); err != nil {
		logger.Error("processor stop failed", "error", err)
		return 1
	}
	if failed {
		return 1
	}
	return 0
}

// open connects to NATS with the processor's own reply inbox, checks the stores and durables the
// processor uses, opens the processor on them and starts it, and declares it ready once it has
// started. Run's answer goes to ran. The processor reaches only the NATS_URLS its operator set:
// that typed decision (bus.WithRemoteNATSAuthorization) is never taken from a delivery or an
// unrestricted lookup.
func open(ctx context.Context, values processor.Values, server *processor.Server, registry *metrics.Registry, logger *slog.Logger, stderr io.Writer, ran chan error) error {
	client, err := bus.Connect(values.NATSURLs, bus.WithName(name), bus.WithStreamMessageReads(), bus.WithInboxPrefix(bus.IntakeProcessorInbox),
		bus.WithEnvironment(values.Lookup), bus.WithRemoteNATSAuthorization(true), bus.WithLogger(logger))
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			client.Close()
		}
	}()
	server.Waiting("waiting for the processor's stores and durables")
	differences := registry.NewCounter(stores.DifferencesMetric, "Store settings that differ from the declared topology.")
	if err := stores.Check(ctx, client.JS(), stores.Processor, logger, differences); err != nil {
		return err
	}
	holder := id.New()
	lines := logging.NewWithWriter(holder, stderr)
	cipher, enrollment, err := processorCipher(values)
	if err != nil {
		return err
	}
	getenv := func(name string) string { value, _ := values.Lookup(name); return value }
	credential, err := github.DispatchCredential(getenv, logger)
	if err != nil {
		return err
	}
	running, err := processor.New(processor.Config{
		Bus:               client,
		Publisher:         ghrename.Publishing(client, values.Renames, lines),
		Hooks:             values.Hooks,
		Cipher:            cipher,
		ReadProfile:       values.GitHubReadProfile,
		DispatchURL:       values.DispatchURL,
		Dispatch:          github.DispatchTransport(credential, nil),
		FaultRepositories: values.FaultRepositories,
		Holder:            holder,
		VerdictAppID:      values.VerdictAppID,
		MentionTrigger:    values.MentionTrigger,
		Verify:            values.Verify,
		MergeWindowApp:    values.MergeWindowApp,
		Clock:             clock.Real(),
		Logger:            lines,
		Metrics:           registry,
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := server.OpenAdmin(values.AdminListen, running); err != nil {
		return err
	}
	go enrollment.run(ctx, logger)
	go github.KeepDispatchCredential(ctx, credential, logger)
	go func() { ran <- running.Run(context.Background()) }()
	select {
	case <-running.Started():
	case err := <-ran:
		return err
	}
	keep = true
	server.Ready(client.Connected, running.Stalled, running.Drain)
	return nil
}

// usage writes the command's usage, with each setting it reads.
func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nWebhook intake's private processor: it processes each stored delivery to its end, runs the\nCI fold, keeps the held records and reclaims the bodies no delivery names. It reads only these\nsettings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range processor.Settings() {
		required := ""
		if row.Required != "" {
			required = "; required " + row.Required
		}
		fmt.Fprintf(table, "  %s\t%s (default: %s; %s%s)\n", row.Name, row.Description, row.Default, row.RuleText, required)
	}
	_ = table.Flush()
}
