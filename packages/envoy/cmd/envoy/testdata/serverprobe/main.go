// Command serverprobe calls each package that a server, which links no cobra, may import.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoytools"
)

func main() {
	_ = problem.Write(os.Stdout, len(os.Args) > 1, problem.Problem{Code: "PROBE", Detail: envoytools.Tools()[0].Name})
}
