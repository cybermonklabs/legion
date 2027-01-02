package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/cmd/agent-host/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := app.Run(ctx, os.Args[1:], os.LookupEnv, app.Streams{In: os.Stdin, Out: os.Stdout, Err: os.Stderr})
	stop()
	os.Exit(status)
}
