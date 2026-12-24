//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rewriteReadBound = time.Second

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
