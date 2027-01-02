//go:build testhooks

package inbox

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var LockInboxAgentRootsForTest = lockInboxAgentRoots

func LockInboxThreadsForTest(ctx context.Context, tx pgx.Tx, login, thread, project string) error {
	read := newInboxReadThreads()
	read.threads, read.projects[thread] = []string{thread}, project
	return lockInboxThreads(ctx, tx, login, read)
}

var MarkedAgentStatesForTest, MarkedAgentPageForTest = everyAgent.marked, pageOfAgents.marked
