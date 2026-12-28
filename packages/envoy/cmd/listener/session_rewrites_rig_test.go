//go:build testhooks

package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	rewriteTriedAgainLine = "session entry rewrite failed; it is tried again"
	rewriteStoppedLine    = "session entry rewrite not made: the listener stopped"
)

type rewriteRig struct {
	*causeRig
	rewrites          *sessionRewrites
	sends             *bucketWriteProbe
	client, interests *testnats.Proxy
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
