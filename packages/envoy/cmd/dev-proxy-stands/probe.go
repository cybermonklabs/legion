// packages/envoy/cmd/dev-proxy-stands/probe.go
// The `probe-private` and `probe-bound` subcommands: the two Go clients the airlock's checks
// drive, so that what a Go consumer behind the airlock does is read off a Go program rather
// than inferred from curl.
//
// They are subcommands of this binary rather than programs scripts/airlock-check.sh writes out
// and builds, so that CI compiles and vets them with everything else here. Each is still a
// plain Go HTTP client over the standard library alone: it reads the proxy, NO_PROXY and the
// trust bundle from its own environment, as net/http does for any Go program, and that is the
// whole point of the probe.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

const privateAddress = "https://10.11.12.13/"

func runProbePrivate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dev-airlock-stands probe-private", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dev-airlock-stands probe-private: unexpected argument %q\n", fs.Arg(0))
		return exitUsageError
	}
	start := time.Now()
	client := &http.Client{Timeout: 8 * time.Second}
	answer, err := client.Get(privateAddress)
	if err != nil {
		fmt.Fprintf(stdout, "error after %dms: %v\n", time.Since(start).Milliseconds(), err)
		return 0
	}
	defer func() { _ = answer.Body.Close() }()
	fmt.Fprintf(stdout, "status %d after %dms\n", answer.StatusCode, time.Since(start).Milliseconds())
	return 0
}

func runProbeBound(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dev-airlock-stands probe-bound", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dev-airlock-stands probe-bound: unexpected argument %q\n", fs.Arg(0))
		return exitUsageError
	}
	request, err := http.NewRequest(http.MethodGet, os.Getenv("AIRLOCK_S_URL")+"/go", nil)
	if err != nil {
		fmt.Fprintln(stdout, "error", err)
		return 0
	}
	request.Header.Set("Authorization", "Bearer "+os.Getenv("AIRLOCK_DEMO_TOKEN"))
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		fmt.Fprintln(stdout, "error", err)
		return 0
	}
	defer func() { _ = answer.Body.Close() }()
	fmt.Fprintln(stdout, answer.StatusCode)
	return 0
}
