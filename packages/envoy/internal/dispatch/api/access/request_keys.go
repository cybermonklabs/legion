package access

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func (*Server) KeyedRunLimit() time.Duration { return contracts.IdempotencyRunLimit }
