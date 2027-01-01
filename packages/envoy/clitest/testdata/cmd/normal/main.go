// Command normal is the clitest command fixture with sensitive mode off: it echoes refused words
// and suggests commands, as cobra does.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clitest/testdata/command"
)

func main() {
	os.Exit(command.Main(command.Mode{}, os.Args[1:], os.Stdout, os.Stderr))
}
