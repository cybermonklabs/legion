package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routefile"
)

func routeFileName(method, pattern string) (string, error) {
	return routefile.Name(method, pattern)
}

func isRouteFile(name string) bool {
	return routefile.Is(name)
}
