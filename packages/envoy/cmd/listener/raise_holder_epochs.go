package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
)

const raiseHolderEpochsCommand = "raise-holder-epochs"

const raiseHolderEpochsHelp = `usage: envoy-listener raise-holder-epochs

Gives every standing role claim of the role bucket (envoy_roles) a new holder epoch above the
one it carries, each in one write conditional on the claim it read, and prints one line:

  raised <n>; left <m> that a write changed first; left <k> unreadable; failed <f>

It exits 0 only when m, k and f are all 0, else 1, and 2 for bad arguments. Each of the f raises
that failed is named on standard error with its error.

Run it while no listener serves the bucket: a restore of the role bucket runs it after the
restore and before any listener starts on the restored store, so no epoch answered before the
restore is answered again. A second run raises every claim again, which is safe: an epoch only
ever rises.

It reaches NATS as the listener does, with the listener's own settings (NATS_URLS,
ENVOY_MACHINE_ID, the listener's NATS credential and, for an edge listener, ENVOY_EDGE_PROJECTS),
and opens the role bucket alone: it creates no bucket and no stream.
`

func runRaiseHolderEpochs(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("envoy-listener "+raiseHolderEpochsCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(stdout, raiseHolderEpochsHelp)
			return 0
		}
		_, _ = fmt.Fprint(stderr, raiseHolderEpochsHelp)
		return 2
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s takes no arguments, and was given %q\n", raiseHolderEpochsCommand, flags.Args())
		return 2
	}
	cfg, err := config.Load(9020)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: %v\n", raiseHolderEpochsCommand, err)
		return 1
	}
	options, err := raiseHolderEpochsDialOptions(cfg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: %v\n", raiseHolderEpochsCommand, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := bus.Connect(cfg.NATSURLs, options...)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: connect to NATS: %v\n", raiseHolderEpochsCommand, err)
		return 1
	}
	defer client.Close()
	registry, err := store.OpenRoleClaims(ctx, client.Conn)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: open the role bucket %s: %v\n", raiseHolderEpochsCommand, bus.RoleClaimBucket, err)
		return 1
	}
	return raiseHolderEpochs(ctx, registry, stdout, stderr)
}

func raiseHolderEpochsDialOptions(cfg config.Service) ([]bus.ConnectOption, error) {
	options := append(listenerBuildDialOptions(), bus.WithName("envoy-"+raiseHolderEpochsCommand))
	if len(cfg.EdgeProjects) == 0 {
		return options, nil
	}
	edge, err := newEdgeGrant(cfg.MachineID, cfg.EdgeProjects, metrics.New())
	if err != nil {
		return nil, err
	}
	return append(options, edge.connectOptions()...), nil
}

func raiseHolderEpochs(ctx context.Context, registry *store.Registry, out, stderr io.Writer) int {
	if selectedControl == "raise-does-not-wait" {
		return raiseHolderEpochsControlRaiseDoesNotWait(ctx, registry, out, stderr)
	}
	var stops kvwatch.ScanStops
	defer stops.Wait() // the caller closes the connection, and a scan that stops after that warns of a failure
	raise, err := registry.RaiseHolderEpochs(stops.Context(ctx))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: %v\n", raiseHolderEpochsCommand, err)
		return 1
	}
	if len(raise.Failures) > 0 {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: %v\n", raiseHolderEpochsCommand, errors.Join(raise.Failures...))
	}
	if _, err := fmt.Fprintf(out, "raised %d; left %d that a write changed first; left %d unreadable; failed %d\n", raise.Raised, raise.Changed, raise.Unreadable, len(raise.Failures)); err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: write the result line: %v\n", raiseHolderEpochsCommand, err)
		return 1
	}
	if raise.Changed != 0 || raise.Unreadable != 0 || len(raise.Failures) != 0 {
		return 1
	}
	return 0
}

func raiseHolderEpochsControlRaiseDoesNotWait(ctx context.Context, registry *store.Registry, out, stderr io.Writer) int {
	var stops kvwatch.ScanStops
	raise, err := registry.RaiseHolderEpochs(stops.Context(ctx))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: %v\n", raiseHolderEpochsCommand, err)
		return 1
	}
	if len(raise.Failures) > 0 {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: %v\n", raiseHolderEpochsCommand, errors.Join(raise.Failures...))
	}
	if _, err := fmt.Fprintf(out, "raised %d; left %d that a write changed first; left %d unreadable; failed %d\n", raise.Raised, raise.Changed, raise.Unreadable, len(raise.Failures)); err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: write the result line: %v\n", raiseHolderEpochsCommand, err)
		return 1
	}
	if raise.Changed != 0 || raise.Unreadable != 0 || len(raise.Failures) != 0 {
		return 1
	}
	return 0
}
