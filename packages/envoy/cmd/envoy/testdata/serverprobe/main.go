// Command serverprobe calls each package that a server, which links no cobra, may import.
package main

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/slackpost"
)

func main() {
	_ = problem.Write(os.Stdout, len(os.Args) > 1, envoyops.Problem(errors.New(strings.Join(os.Args, " "))))
	_ = slackpost.Serve(context.Background(), os.LookupEnv, os.Stdin, os.Stdout)
}
