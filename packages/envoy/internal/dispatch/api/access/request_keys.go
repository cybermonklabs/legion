package access

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func (s *Server) KeyedRunLimit() time.Duration {
	if s.RequestKeyRunLimit > 0 {
		return s.RequestKeyRunLimit
	}
	return contracts.IdempotencyRunLimit
}
