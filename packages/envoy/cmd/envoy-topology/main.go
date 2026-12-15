// Command envoy-topology applies and checks Envoy's declared JetStream topology, as `envoy-infra
// topology` does (internal/topology/command). The envoy image carries it for the hub's
// provisioning Job, which runs `envoy-topology apply` with the token the auth service admits as
// the topology service.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/internal/topology/command"
)

// main cancels the command's context on an interrupt or SIGTERM, so a request in flight ends with
// its own error rather than the process dying under it.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := command.Command(ctx, "envoy-topology", os.Args[1:], os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}
