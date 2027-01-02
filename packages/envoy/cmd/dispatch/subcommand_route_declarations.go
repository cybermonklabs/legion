package main

import (
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/app"
)

func writeRouteDeclarations(args []string, stdout, stderr io.Writer) int {
	return writeRegistry("route-declarations", "routes", args, app.RouteDeclarations, stdout, stderr)
}
