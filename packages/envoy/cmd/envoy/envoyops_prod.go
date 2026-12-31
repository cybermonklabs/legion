//go:build !testhooks

package main

import (
	"time"

	"github.com/sjawhar/envoy/agentsession"
)

func processAncestry() agentsession.Ancestry { return agentsession.ProcessAncestry }

func socketTimeout() time.Duration { return 0 }

func previewWithoutRead() bool { return false }

func detect() func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection { return nil }
