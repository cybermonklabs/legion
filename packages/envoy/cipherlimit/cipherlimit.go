package cipherlimit

import (
	"time"

	"github.com/sjawhar/envoy/internal/ratelimit"
)

func RetryAfterSeconds(wait time.Duration) int { return ratelimit.RetryAfterSeconds(wait) }
