package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	args := os.Args[1:]
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: event-jobs code-survival")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch args[0] {
	case "code-survival":
		err = runCodeSurvival(ctx)
	default:
		fmt.Fprintln(os.Stderr, "usage: event-jobs code-survival")
		os.Exit(2)
	}
	if err != nil {
		slog.Error("event job failed", "job", args[0], "error", err)
		os.Exit(1)
	}
}
