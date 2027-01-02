package access

import (
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
)

func (*Server) KeyedRunLimit() time.Duration { return contracts.IdempotencyRunLimit }
