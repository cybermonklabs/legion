// Command audit-reader is envoy-audit-reader, which records each write of a stream on the Envoy hub and
// each request for a stream that the hub lacks.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	command := auditreader.Command{Stdout: os.Stdout, Stderr: os.Stderr, Timing: auditreader.Deployed()}
	os.Exit(command.Run(ctx, os.Args[1:]))
}
