// Command pulumi-resource-envoy-infra is the envoy-infra Pulumi plugin: Pulumi starts it and
// talks to it over gRPC.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/natschart"
	"github.com/cybermonklabs/legion/packages/envoy/infra/provider"
)

var version = "0.0.0-dev" // -ldflags "-X main.version=<X.Y.Z>" in release-envoy-infra.yaml's build job

func main() {
	if err := errors.Join(run(), natschart.Close()); err != nil {
		fmt.Fprintf(os.Stderr, "envoy-infra: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	prov, err := provider.New()
	if err != nil {
		return err
	}
	return prov.Run(context.Background(), "envoy-infra", version)
}
