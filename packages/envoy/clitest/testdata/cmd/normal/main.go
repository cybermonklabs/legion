// Command normal is the clitest command fixture with sensitive mode off: it echoes refused words
// and suggests commands, as cobra does, and a refused completion request names the words it
// refused. With -ldflags=-X main.completion=cobra it passes completion requests to cobra, whose
// answer to a refused request names the refused word at some positions only.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clitest/testdata/command"
)

var completion string

func main() {
	os.Exit(command.Main(command.Mode{CobraComplete: completion == "cobra"}, os.Args[1:], os.Stdout, os.Stderr))
}
