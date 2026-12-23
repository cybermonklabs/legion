package main

// raise_holder_epochs.go is the listener binary's one command besides serving:
// `envoy-listener raise-holder-epochs`, the raise of the holder epoch of every standing role claim
// (store.Registry.RaiseHolderEpochs) that a restore of the role bucket runs before any listener
// serves the restored store, so no epoch a listener answered before the restore is answered again
// or passed.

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
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
)

// raiseHolderEpochsCommand is the first argument that runs the raise rather than the listener
// (main reads it before config.Load).
const raiseHolderEpochsCommand = "raise-holder-epochs"

// raiseHolderEpochsHelp is the command's --help.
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

// runRaiseHolderEpochs is the command run with args, the arguments after its name, writing its
// line to stdout and every refusal to stderr, and answers the process's exit status. It takes no
// argument but --help (or -h), which prints raiseHolderEpochsHelp to stdout and answers 0. It
// reads the listener's configuration (config.Load), connects as the listener's main client does
// but owns no stream (bus.Connect, with an edge listener's connect options where
// ENVOY_EDGE_PROJECTS names a project), opens the role bucket alone (store.OpenRoleClaims) and
// raises (raiseHolderEpochs), until the raise ends or the process is interrupted.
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
	dialOptions := listenerDialOptions()
	cfg, err := config.Load(9020)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-listener %s: %v\n", raiseHolderEpochsCommand, err)
		return 1
	}
	options := append([]bus.ConnectOption{bus.WithName("envoy-" + raiseHolderEpochsCommand)}, dialOptions...)
	if len(cfg.EdgeProjects) > 0 {
		edge, err := newEdgeGrant(cfg.MachineID, cfg.EdgeProjects, metrics.New())
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "envoy-listener %s: %v\n", raiseHolderEpochsCommand, err)
			return 1
		}
		options = append(edge.connectOptions(), options...)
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

// raiseHolderEpochs raises every standing claim of registry's role bucket within ctx
// (store.Registry.RaiseHolderEpochs), writes to stderr the error of each raise that failed, and
// writes to out the one line of what it raised and what it left. It answers 0 only when it left
// nothing - no claim a write changed first, no record it cannot read, and no raise that failed -
// and that line was written, and 1 otherwise. A raise that could not list the bucket writes its
// error to stderr and answers 1.
func raiseHolderEpochs(ctx context.Context, registry *store.Registry, out, stderr io.Writer) int {
	raise, err := registry.RaiseHolderEpochs(ctx)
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
