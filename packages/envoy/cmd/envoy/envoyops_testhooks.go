//go:build testhooks

package main

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/envoyops/envoyopstest/seam"
)

func processAncestry() agentsession.Ancestry { return seam.Ancestry(settings.Lookup) }

func socketTimeout() time.Duration { return seam.SocketTimeout(settings.Lookup) }

func detect() func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection {
	return seam.Detect(settings.Lookup)
}

func listenerTransport() http.RoundTripper { return seam.ListenerTransport(settings.Lookup) }

func socketDialed() func() { return seam.SocketDialed(settings.Lookup) }
