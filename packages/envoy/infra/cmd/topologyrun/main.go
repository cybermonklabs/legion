// Command topologyrun runs `envoy-infra topology` alone.
package main

import (
	"context"
	"os"

	"github.com/sjawhar/envoy/infra/topology"
)

func main() { os.Exit(topology.Command(context.Background(), os.Args[1:], os.Stdout, os.Stderr)) }
