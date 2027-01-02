package wirekit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const BlockIndexOwedRetryAfter = int(docs.BlockIndexOwedWait / time.Second)
