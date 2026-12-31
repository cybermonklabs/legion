// Command serverprobe makes the tool server as a server, which links no cobra, makes it.
package main

import (
	"os"

	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoytools"
)

func main() {
	detail := envoytools.Tools()[0].Name
	if _, err := envoytools.NewServer(envoytools.Options{Version: "probe"}); err != nil {
		detail = err.Error()
	}
	_ = problem.Write(os.Stdout, len(os.Args) > 1, problem.Problem{Code: "PROBE", Detail: detail})
}
