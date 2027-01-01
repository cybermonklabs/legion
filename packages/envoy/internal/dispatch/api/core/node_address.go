package core

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

const BlockIndexOwedRetryAfter = int(docs.BlockIndexOwedWait / time.Second)

// BlockIndexOwed refuses a read of block, whose document's newest version is not indexed. Its words
// say what a request sent again under the same Idempotency-Key gets on the route that ctx mounts.
func BlockIndexOwed(ctx context.Context, document, block string, version int) error {
	retry := "as a new request: a write sent again under the same Idempotency-Key gets this answer again"
	if route, mounted := MountedRoute(ctx); mounted && route.ReleasesRefusals() {
		retry = "under the same Idempotency-Key or a new one: this answer is not kept, so the request runs again"
	}
	refusal := Errorf(apicode.BlockIndexOwed,
		"the block index of %s is owed: version %d of it is not indexed, so %s cannot answer now. Nothing was written. Retry after %d seconds %s. While the index stays owed, the server can refuse that request too",
		document, version, block, BlockIndexOwedRetryAfter, retry)
	refusal.RetryAfter = BlockIndexOwedRetryAfter
	return refusal
}
