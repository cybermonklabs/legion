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
