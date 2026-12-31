//go:build !testhooks

package main

import (
	"time"

	"github.com/sjawhar/envoy/agentsession"
)

func processAncestry() agentsession.Ancestry { return agentsession.ProcessAncestry }

func socketTimeout() time.Duration { return 0 }
