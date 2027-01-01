package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/metrics"

type ServerAuthState struct {
	AuthSeconds *metrics.Histogram `json:"-" dispatch:"private"`
}
