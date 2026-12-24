package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	rewriteTriedAgainLine = "session entry rewrite failed; it is tried again"
	rewriteStoppedLine    = "session entry rewrite not made: the listener stopped"
)

const rewriteReadBound = time.Second

type rewriteRig struct {
	*causeRig
	rewrites          *sessionRewrites
	sends             *bucketWriteProbe
	client, interests *testnats.Proxy
}

func wireSessionRewrites(t *testing.T, rig *causeRig) *sessionRewrites {
	t.Helper()
	rewrites := newSessionRewrites(rig.harness.sessions, clock.Real(), rig.deps.checkCounters.SessionConsumerRepairRewrites, rig.harness.config.logger)
	rig.deps.consumers.rewrites = rewrites
	t.Cleanup(func() {
		rewrites.stopping()
		rewrites.close()
		rewrites.await(testwait.Context(t))
	})
	return rewrites
}

func (r *rewriteRig) window(t *testing.T, keys ...string) *rewriteWindow {
	t.Helper()
	return newRewriteWindow(t, r.sends, r.met, keys...)
}

func (r *rewriteRig) warned(line, sessionID string) int {
	return len(edgeSessionLogLines(r.harness.logs.String(), "WARN", line, sessionID))
}

func (r *rewriteRig) parts(server *http.Server) listenerParts {
	return listenerParts{
		server:   server,
		client:   r.harness.client,
		lane:     roleLane{forwards: r.harness.config.roleForwards},
		delivery: r.deps.consumers,
		rewrites: r.rewrites,
	}
}
