//go:build !testhooks

package main

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/agentsession"
)

func processAncestry() agentsession.Ancestry { return agentsession.ProcessAncestry }

func socketTimeout() time.Duration { return 0 }

func detect() func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection { return nil }

func listenerTransport() http.RoundTripper { return nil }

func socketDialed() func() { return nil }
