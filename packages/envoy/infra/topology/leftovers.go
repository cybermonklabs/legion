package topology

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/nats-io/nats.go"

	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
)

func clearLeftover(ctx context.Context, conn reconcile.Requester, remove bool, program string, stdout, stderr io.Writer) {
	line, err := reconcile.ClearLeftover(ctx, conn, remove)
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, nats.ErrPermissionViolation) {
			err = cause
		}
		stderrf(stderr, "%s: the leftover of earlier releases: %v\n", program, err)
		return
	}
	if line == "" {
		return
	}
	if _, err := fmt.Fprintln(stdout, line); err != nil {
		printOutputError(stderr, program, "what it found of earlier releases", err)
	}
}
