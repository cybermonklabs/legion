// Command normal is the clitest command fixture with sensitive mode off: it echoes refused words
// and suggests commands, as cobra does, and a refused completion request names the words it
// refused. With -ldflags=-X main.completion=quiet a refused completion request prints its
// directive alone, as in sensitive mode; with -X main.completion=noted it prints cobra's fixed
// note on standard error, which names no refused word.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clitest/testdata/command"
)

var completion string

func main() {
	m := command.Mode{QuietRefusedCompletion: completion == "quiet", NotedRefusedCompletion: completion == "noted"}
	os.Exit(command.Main(m, os.Args[1:], os.Stdout, os.Stderr))
}
