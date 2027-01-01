package topology

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/nats-io/nats.go"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// clearLeftover looks for the leftover stream where the run's stores hold the log: it stands only on the
// servers of the log.
func clearLeftover(ctx context.Context, conn reconcile.Requester, stores []topology.Store, remove bool, program string, stdout, stderr io.Writer) {
	if !slices.ContainsFunc(stores, func(store topology.Store) bool { return store.Name() == topology.Stream }) {
		return
	}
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
