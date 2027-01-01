package access

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func (*Server) KeyedRunLimit() time.Duration { return contracts.IdempotencyRunLimit }
