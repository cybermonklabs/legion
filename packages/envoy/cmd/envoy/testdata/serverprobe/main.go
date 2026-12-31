// Command serverprobe calls each package that a server, which links no cobra, may import.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clikit/problem"
)

func main() {
	_ = problem.Write(os.Stdout, len(os.Args) > 1, problem.Problem{Code: "PROBE"})
}
