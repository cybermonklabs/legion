package main

import (
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
)

func writeRouteDeclarations(args []string, stdout, stderr io.Writer) int {
	return writeRegistry("route-declarations", "routes", args, api.RouteDeclarations, stdout, stderr)
}
