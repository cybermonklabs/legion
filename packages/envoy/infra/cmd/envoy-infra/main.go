package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/infra/render"
	"github.com/sjawhar/envoy/infra/roles"
	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/heldcmd"
)

var version = "0.0.0-dev"

var stores = seed.Stores{seed.AWSSecretsManager: seed.AWS, seed.GCPSecretManager: seed.GCP}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, stores, routes.OpenKubectl)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, stores seed.Stores, open routes.Opener) int {
	// deps are a real run's Deps of the writer hold's commands: hold, streams update and census,
	// store and buckets. hub-restore's abort and the census reconcile the daemon stores' stream ids with
	// the writer deps.Readers.Stores names, and the census reads the recorded session consumers and
	// fresh names with the others. They are envoy-infra consumer-names', which this build does not
	// carry, so it sets no deps.Readers: every census, and an abort that has daemon stores to
	// reconcile, is UNKNOWN.
	deps := writerhold.RealDeps()
	if len(args) > 0 && args[0] == "seed" {
		return seed.Command(ctx, args[1:], stdout, stderr, stores)
	}
	if len(args) > 0 && args[0] == "render" {
		return render.Command(args[1:], stdout, stderr)
	}
	if len(args) > 0 {
		if code, held := heldcmd.Run(ctx, args[0], args[1:], stdout, stderr, deps); held {
			return code
		}
	}
	if len(args) > 0 && args[0] == "routes" {
		return routes.Command(ctx, args[1:], stdout, stderr, open)
	}
	if len(args) > 0 && args[0] == "topology" {
		return topology.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "roles" {
		return roles.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 1 && args[0] == "--version" {
		if _, err := fmt.Fprintln(stdout, version); err != nil {
			stderrf(stderr, "envoy-infra: could not print the version: %v\n", err)
			return 1
		}
		return 0
	}
	help := len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help")
	if !help {
		stderrf(stderr, "envoy-infra: the command is seed, render, routes, topology, roles, streams, store, buckets or hold, or --version alone\n")
	}
	stderrf(stderr, "usage: envoy-infra --version\n")
	seed.Command(ctx, []string{"--help"}, stdout, stderr, stores)
	render.Command([]string{"--help"}, stdout, stderr)
	heldcmd.Run(ctx, "buckets", []string{"--help"}, stdout, stderr, deps)
	heldcmd.Run(ctx, "hold", []string{"--help"}, stdout, stderr, deps)
	routes.Command(ctx, []string{"--help"}, stdout, stderr, open)
	heldcmd.Run(ctx, "streams", []string{"--help"}, stdout, stderr, deps)
	heldcmd.Run(ctx, "store", []string{"--help"}, stdout, stderr, deps)
	topology.Command(ctx, []string{"--help"}, stdout, stderr)
	roles.Command(ctx, []string{"--help"}, stdout, stderr)
	if help {
		return 0
	}
	return 2
}

func stderrf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}
