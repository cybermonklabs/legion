package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

// sessionRewrites are the rewrites of a session's entry, unchanged, that a cause met on this
// listener for a session another listener may answer asks for (ask), so that listener's next
// compare-and-swap at the revision it keeps is lost and it registers the session in full: each
// rewrite is an attempt of session.SessionRegistry.RewriteUnchanged, counted on sent, and tried
// again on clock's timers after an attempt that fails. The ordered stop tells it the stop has
// begun (stopping), stops taking rewrites (close) and waits for the rewrites it holds (await).
//
// This build makes no rewrite: ask, stopping, close and await each do nothing.
type sessionRewrites struct {
	registry *session.SessionRegistry
	// clock arms the waits between a rewrite's attempts: the real clock in main, and a fake a test
	// moves itself.
	clock  clock.Clock
	sent   bus.Sent
	logger *logging.Logger
}

// newSessionRewrites is the rewrites of registry's entries, their waits armed on clk and their
// compare-and-swaps counted on sent, their lines written through logger.
func newSessionRewrites(registry *session.SessionRegistry, clk clock.Clock, sent bus.Sent, logger *logging.Logger) *sessionRewrites {
	return &sessionRewrites{registry: registry, clock: clk, sent: sent, logger: logger}
}

// ask asks for a rewrite of sessionID's entry. It does nothing in this build.
func (s *sessionRewrites) ask(sessionID string) {}

// stopping tells the rewrites that the listener's stop has begun. It does nothing in this build.
func (s *sessionRewrites) stopping() {}

// close stops taking rewrites. It does nothing in this build.
func (s *sessionRewrites) close() {}

// await waits within ctx for every rewrite held. It does nothing in this build, which holds none.
func (s *sessionRewrites) await(ctx context.Context) {}
