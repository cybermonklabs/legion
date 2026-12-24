// Command envoy-infra is envoy-infra's command line. seed writes a NATS nkey user seed into a
// secret store and checks and verifies the one stored there (package seed); render prints what the
// AWS components register, for a program that needs it outside Pulumi (package render); buckets
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// creates the KV buckets a listener copies that are absent, checks that no writer of them runs,
// and refuses recreate until a recreate that runs inside the writer hold, `envoy-infra hold`,
// replaces the refusal (package buckets); routes records a clustered hub's pods at its route
// authorization's env stage and checks its routes once authorization is on (package routes);
// topology applies and checks the hub's declared JetStream stores and consumers (package
// topology); roles generation advance and show raise and read a role's holder generation in its
// Cloud Storage object (package roles); and `envoy-infra --version` prints the release it was
// built as.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// creates, recreates, backs up and restores the KV buckets a listener copies (package buckets);
// hold sets, proves and releases the NATS writer hold on the clustered hub (package writerhold);
// routes records a clustered hub's pods at its route authorization's env stage and checks its
// routes once authorization is on (package routes); streams (writerhold.StreamsCommand) checks the
// JetStream streams Envoy declares beside the NATS auth service with streams check (package
// streams), and makes and censuses them with streams update and streams census, the writer hold's
// held commands; topology applies and checks the hub's declared JetStream stores and consumers
// (package topology); and `envoy-infra --version` prints the release it was built as. The words of
// the writer hold's commands, hold, streams and buckets, are routed through writerhold/heldcmd.
=======
// creates, recreates, backs up and restores the KV buckets a listener copies (package buckets);
// hold sets, proves and releases the NATS writer hold on the clustered hub, and audits and
// rewrites the session consumers' selection records that carry no TTL (package writerhold);
// routes records a clustered hub's pods at its route authorization's env stage and checks its
// routes once authorization is on (package routes); streams (writerhold.StreamsCommand) checks the
// JetStream streams Envoy declares beside the NATS auth service with streams check (package
// streams), and makes and censuses them with streams update and streams census, the writer hold's
// held commands; topology applies and checks the hub's declared JetStream stores and consumers
// (package topology); store backs up the stores the topology table marks for backup to Cloud
// Storage, restores one from its archive and stamps a new stream id after a lost quorum (package
// store); and `envoy-infra --version` prints the release it was built as. The words of the writer
// hold's commands, hold, streams and buckets, are routed through writerhold/heldcmd.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/render"
	"github.com/sjawhar/envoy/infra/roles"
	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/infra/store"
	"github.com/sjawhar/envoy/infra/topology"
)

var version = "0.0.0-dev" // -ldflags "-X main.version=<X.Y.Z>" in the release job

// stores are the secret stores `envoy-infra seed --store` names.
var stores = seed.Stores{seed.AWSSecretsManager: seed.AWS, seed.GCPSecretManager: seed.GCP}

// main cancels the command's context on an interrupt or SIGTERM rather than dying at once, so a
// write in flight ends as the command reports any write whose answer never came: with the public
// key it printed before the write and an error telling the operator to check the secret.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, stores, routes.OpenKubectl)
	stop()
	os.Exit(code)
}

// run runs the command line args, the words after the program's name, and returns its exit code.
// stores are the seed command's stores, and open the Source the routes command reads a hub through.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, stores seed.Stores, open routes.Opener) int {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// deps are a real run's Deps of the writer hold's commands: hold, streams update and census,
	// and buckets. hub-restore's abort and the census reconcile the daemon stores' stream ids with
	// the writer deps.Readers.Stores names, and the census reads the recorded session consumers and
	// fresh names with the others. They are envoy-infra consumer-names', which this build does not
	// carry, so it sets no deps.Readers: every census, and an abort that has daemon stores to
	// reconcile, is UNKNOWN.
	deps := writerhold.RealDeps()
=======
	// deps are a real run's Deps of the writer hold's commands: hold, streams update and census,
	// buckets, and store restore and new-epoch run as the hold's operator. hub-restore's abort and
	// the census reconcile the daemon stores' stream ids with the writer deps.Readers.Stores names,
	// and the census reads the recorded session consumers and fresh names with the others. They are
	// envoy-infra consumer-names', which this build does not carry, so it sets no deps.Readers:
	// every census, and an abort that has daemon stores to reconcile, is UNKNOWN.
	deps := writerhold.RealDeps()
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if len(args) > 0 && args[0] == "seed" {
		return seed.Command(ctx, args[1:], stdout, stderr, stores)
	}
	if len(args) > 0 && args[0] == "render" {
		return render.Command(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "buckets" {
		return buckets.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "routes" {
		return routes.Command(ctx, args[1:], stdout, stderr, open)
	}
	if len(args) > 0 && args[0] == "topology" {
		return topology.Command(ctx, args[1:], stdout, stderr, os.Getenv)
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	if len(args) > 0 && args[0] == "roles" {
		return roles.Command(ctx, args[1:], stdout, stderr)
	}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	if len(args) > 0 && args[0] == "store" {
		return store.Command(ctx, args[1:], stdout, stderr, store.RealDeps(deps))
	}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if len(args) == 1 && args[0] == "--version" {
		if _, err := fmt.Fprintln(stdout, version); err != nil {
			fmt.Fprintf(stderr, "envoy-infra: could not print the version: %v\n", err)
			return 1
		}
		return 0
	}
	help := len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help")
	if !help {
		// The words given are not echoed: a seed pasted there must not reach the terminal.
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		fmt.Fprintln(stderr, "envoy-infra: the command is seed, render, buckets, routes, topology or roles, or --version alone")
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		fmt.Fprintln(stderr, "envoy-infra: the command is seed, render, routes, topology, streams, buckets or hold, or --version alone")
=======
		fmt.Fprintln(stderr, "envoy-infra: the command is seed, render, routes, streams, buckets, hold, topology or store, or --version alone")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	fmt.Fprintln(stderr, "usage: envoy-infra --version")
	seed.Command(ctx, []string{"--help"}, stdout, stderr, stores)
	render.Command([]string{"--help"}, stdout, stderr)
	buckets.Command(ctx, []string{"--help"}, stdout, stderr)
	routes.Command(ctx, []string{"--help"}, stdout, stderr, open)
	topology.Command(ctx, []string{"--help"}, stdout, stderr, os.Getenv)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	roles.Command(ctx, []string{"--help"}, stdout, stderr)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	store.Command(ctx, []string{"--help"}, stdout, stderr, store.RealDeps(deps))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if help {
		return 0
	}
	return 2
}
