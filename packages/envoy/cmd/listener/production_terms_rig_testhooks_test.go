//go:build testhooks

package main

import (
	"io"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/logging"
)

func newTermWeightRig(t *testing.T, owns, chunked bool) *termWeightRig {
	t.Helper()
	natsURL := counterFixtureURL(t, chunked)
	r := &termWeightRig{productionCounterRig: newProductionCounterRig(t, setupPublishTestClientOn(t, natsURL))}
	r.deps = r.registrationDeps(t)
	r.routes = http.NewServeMux()
	registerV1Routes(r.routes, r.deps, "test-machine", logging.NewWithWriter("test", io.Discard))
	if owns {
		ownTermWeightRig(t, r)
	}
	r.writes = observeTermBucketWrites(t, r.client.Conn, natsURL)
	return r
}
