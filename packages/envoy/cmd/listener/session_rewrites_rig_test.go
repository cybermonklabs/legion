//go:build testhooks

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The lines a rewrite writes at WARN, each naming the session: one for each attempt that fails,
// and one at the stop for each rewrite the stop ends unlanded or a cause after close asks for.
const (
	rewriteTriedAgainLine = "session entry rewrite failed; it is tried again"
	rewriteStoppedLine    = "session entry rewrite not made: the listener stopped"
)

// rewriteReadBound bounds each bucket read of a listener whose connections a row freezes: its
// interest registry's reads (store.WithRequestWait), the fence's among them, and its client's reads
// from a stream's leader (bus.WithBucketReadTimeout), a rewrite's among them. A read made through a
// frozen proxy then fails within it rather than waiting for the restore, which would deliver what
// the proxy held. It holds for every read of the rig from its setup on, so it is a second rather
// than less, which a loaded runner's setup reads still fit in.
const rewriteReadBound = time.Second

// rewriteRig is a listener of a rewrite row: a cause rig whose rewrites are wired as main wires
// them (sessionRewrites, on the real clock, counted on the rig's own
// envoy_session_consumer_repair_rewrites_total), whose session handle records each write it sends
// (sends), and, where the row asks, whose main client and interest registry each reach the server
// through a proxy of its own, so a row freezes the registry's reads without the client's writes, or
// both.
type rewriteRig struct {
	*causeRig
	rewrites *sessionRewrites
	sends    *bucketWriteProbe
	// client and interests are the proxies of the main client and of the interest registry's own
	// connection; nil on a rig the row does not proxy.
	client, interests *testnats.Proxy
}

func newRewriteRig(t *testing.T, url string, owns, proxied bool) *rewriteRig {
	t.Helper()
	return newRewriteRigWith(t, url, owns, proxied, causeRigConfig{})
}

// newRewriteRigWith is newRewriteRig with cfg asked of its cause rig beside what the rewrite rig
// sets itself: its session handle's wrapper, and where the row proxies it, its connections' proxies
// and read bounds.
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

// wireSessionRewrites gives rig's session delivery the rewrites main gives every listener
// (sessionRewrites, on the real clock, counted on the rig's own
// envoy_session_consumer_repair_rewrites_total), stopped, closed and awaited at the row's end as
// the ordered stop does, and answers them.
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

// window opens a rewriteWindow on the rig's writes of keys.
func (r *rewriteRig) window(t *testing.T, keys ...string) *rewriteWindow {
	t.Helper()
	return newRewriteWindow(t, r.sends, r.met, keys...)
}

// warned counts the rig's WARN lines that begin with line and name sessionID.
func (r *rewriteRig) warned(line, sessionID string) int {
	return len(edgeSessionLogLines(r.harness.logs.String(), "WARN", line, sessionID))
}

// parts are the rig's parts the ordered stop takes (stopListener): server, which the row built over
// the rig's routes, the main client its session registry writes through, a role lane holding the
// forwards alone as an edge listener's does, the session delivery and the rewrites; every other
// part is left out, which each stop step accepts.
func (r *rewriteRig) parts(server *http.Server) listenerParts {
	return listenerParts{
		server:   server,
		client:   r.harness.client,
		lane:     roleLane{forwards: r.harness.config.roleForwards},
		delivery: r.deps.consumers,
		rewrites: r.rewrites,
	}
}
