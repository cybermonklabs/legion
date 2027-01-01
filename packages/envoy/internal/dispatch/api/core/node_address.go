package core

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

const BlockIndexOwedRetryAfter = int(docs.BlockIndexOwedWait / time.Second)

func BlockIndexOwed(document, block string, version int) error {
	refusal := Errorf(apicode.BlockIndexOwed,
		"the block index of %s is owed: version %d of it is not indexed, so %s cannot answer now. Nothing was written. Retry after %d seconds as a new request: a write sent again under the same Idempotency-Key gets this answer again. While the index stays owed, the server can refuse the new request too",
		document, version, block, BlockIndexOwedRetryAfter)
	refusal.RetryAfter = BlockIndexOwedRetryAfter
	return refusal
}
