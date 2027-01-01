package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const BlockIndexOwedRetryAfter = int(docs.BlockIndexReconcileInterval / time.Second)
