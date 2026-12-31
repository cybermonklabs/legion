package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/metrics"

type ServerAgentsState struct {
	AgentFrameRelayLatency *metrics.Histogram `json:"-" dispatch:"private"`
}
