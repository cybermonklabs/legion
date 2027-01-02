package wirekit

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/docs"
)

const BlockIndexOwedRetryAfter = int(docs.BlockIndexOwedWait / time.Second)
