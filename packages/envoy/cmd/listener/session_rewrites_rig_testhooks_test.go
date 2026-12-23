//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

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
