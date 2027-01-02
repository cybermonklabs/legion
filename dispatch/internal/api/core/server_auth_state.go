package core

import "github.com/cybermonklabs/legion/internal/metrics"

type ServerAuthState struct {
	AuthSeconds *metrics.Histogram `json:"-" dispatch:"private"`
}
