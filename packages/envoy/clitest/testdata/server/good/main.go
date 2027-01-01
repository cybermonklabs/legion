// Command good is the clitest server fixture, fixture-server, on serverentry with no planted
// fault.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clitest/testdata/serverfixture"
)

func main() {
	server, start := serverfixture.New()
	os.Exit(server.Run(os.Args[1:], os.Stdout, os.Stderr, start))
}
