package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// The stream's test seams: each sets a field that no server a deployment builds sets. The block
// size is the one a test makes small so that a short list spans several blocks; the bound and the
// statement timeout are made short so that a stream ends at them; buffered sends the request down
// the buffered read, the path a read at a cut keeps, as the control of a test that compares the
// stream with it; and the hold runs before each fetch inside the stream's transaction, so a test
// can stop the stream there, end its backend, or run a statement under the transaction's own
// limits. They answer true: a tree of the base commit takes a file of the same name in place of
// this one whose functions set nothing and answer false, since that commit has no stream.

func setIssueStreamBlockSize(served *server, blockSize int) bool {
	served.issueStreamBlockSize = blockSize
	return true
}

func setIssueStreamBound(served *server, bound time.Duration) bool {
	served.deps.IssueStreamBound = bound
	return true
}

func setIssueStreamStatementTimeout(served *server, timeout time.Duration) bool {
	served.issueStreamStatementTimeout = timeout
	return true
}

func setIssueStreamBuffered(served *server, buffered bool) bool {
	served.issueStreamBuffered = buffered
	return true
}

func setIssueStreamBeforeFetch(served *server, hook func(ctx context.Context, fetch int, tx pgx.Tx) error) bool {
	served.issueStreamBeforeFetch = hook
	return true
}
