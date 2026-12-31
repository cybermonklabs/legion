//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

// heldProse stands in for the command-bar model. Each call says that it came in and then waits for
// release. bounded says whether the last call's context had a deadline.
type HeldProse struct {
	Entered chan string
	Release chan struct{}
	Titles  string
	Bounded atomic.Bool
}

func (h *HeldProse) Write(ctx context.Context, _ changeplan.Bound, _, input string) (changeplan.Written, error) {
	_, bounded := ctx.Deadline()
	h.Bounded.Store(bounded)
	h.Entered <- input
	written := changeplan.Written{Words: h.Titles, Tokens: ProseTokens}
	select {
	case <-h.Release:
		return written, nil
	case <-ctx.Done():
		return changeplan.Written{}, ctx.Err()
	}
}

func RunIDOf(path string) string { return strings.TrimPrefix(path, CommandBarRuns+"/") }

type RunLease struct {
	State, Token, Owner string
	Ends                time.Time
	Live                bool
	Kills               int
	Reason              string
}
