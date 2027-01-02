package statekit

import "github.com/sjawhar/envoy/internal/metrics"

type ServerAuthState struct {
	AuthSeconds *metrics.Histogram `json:"-" dispatch:"private"`
}
