package core

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

const BlockIndexOwedRetryAfter = int(docs.BlockIndexReconcileInterval / time.Second)
