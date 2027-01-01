package topology

import (
	"context"
	"fmt"
	"io"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// clearLeftover fails no run: the auth service of an earlier release refuses these calls.
func clearLeftover(ctx context.Context, conn reconcile.Requester, remove bool, program string, stdout, stderr io.Writer) {
	line, err := reconcile.ClearLeftover(ctx, conn, remove)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		stderrf(stderr, "%s: could not clear the leftover of earlier releases: %v\n", program, err)
		return
	}
	if line == "" {
		return
	}
	if _, err := fmt.Fprintln(stdout, line); err != nil {
		printOutputError(stderr, program, "what it found of earlier releases", err)
	}
}
