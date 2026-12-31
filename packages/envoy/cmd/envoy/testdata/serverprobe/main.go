// Command serverprobe calls only the packages that a server may import, which link no cobra.
package main

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/slackpost"
)

func main() {
	detail := envoytools.Tools()[0].Name
	if _, err := envoytools.NewServer(envoytools.Options{Version: "probe"}); err != nil {
		detail = err.Error()
	}
	_ = problem.Write(os.Stdout, len(os.Args) > 1, envoyops.Problem(errors.New(detail+" "+strings.Join(os.Args, " "))))
	_ = slackpost.Serve(context.Background(), os.LookupEnv, "probe", os.Stdin, os.Stdout)
}
