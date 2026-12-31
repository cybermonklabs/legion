//go:build testhooks

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func newRewriteRig(t *testing.T, url string, owns, proxied bool) *rewriteRig {
	t.Helper()
	return newRewriteRigWith(t, url, owns, proxied, causeRigConfig{})
}

func newRewriteRigWith(t *testing.T, url string, owns, proxied bool, cfg causeRigConfig) *rewriteRig {
	t.Helper()
	r := &rewriteRig{sends: &bucketWriteProbe{}}
	cfg.sessionOptions = append(cfg.sessionOptions, session.WithSessionBucketWrap(r.sends.wrap))
	if proxied {
		r.client, r.interests = testnats.StartProxy(t, url), testnats.StartProxy(t, url)
		cfg.clientURL, cfg.interestURL = r.client.URL(), r.interests.URL()
		cfg.clientOptions = []bus.ConnectOption{bus.WithBucketReadTimeout(rewriteReadBound)}
		cfg.storeOptions = []store.OpenOption{store.WithRequestWait(rewriteReadBound)}
	}
	r.causeRig = newCauseRig(t, url, owns, cfg)
	r.rewrites = wireSessionRewrites(t, r.causeRig)
	return r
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
