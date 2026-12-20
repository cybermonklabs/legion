package main

import (
	"context"
	"os"
	"os/signal"
)

// Plan 9 uses string-valued notes rather than numbered Unix signals such as SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}
