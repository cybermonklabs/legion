// Command normal is the clitest command fixture with sensitive mode off: it echoes refused words
// and suggests commands, as cobra does, and a refused completion request names the words it
// refused. With -ldflags=-X main.completion=quiet a refused completion request prints its
// directive alone, as in sensitive mode.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clitest/testdata/command"
)

var completion string

func main() {
	os.Exit(command.Main(command.Mode{QuietRefusedCompletion: completion == "quiet"}, os.Args[1:], os.Stdout, os.Stderr))
}
