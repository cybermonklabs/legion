package agentstream

import "github.com/sjawhar/envoy/clock"

func NewPair(_ clock.Clock, first, _ *NATS) Source { return first }
