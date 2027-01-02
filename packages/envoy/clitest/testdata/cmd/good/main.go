// Command good is the clitest command fixture in sensitive mode, with no planted fault.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clitest/testdata/command"
)

func main() {
	os.Exit(command.Main(command.Mode{Sensitive: true}, os.Args[1:], os.Stdout, os.Stderr))
}
