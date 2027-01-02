//go:build testhooks

package inbox

import (
	"context"

	"github.com/jackc/pgx/v5"
)

var LockInboxAgentRootsForTest = lockInboxAgentRoots

var LockInboxAgentThreadsForTest = lockInboxAgentThreads

func LockInboxThreadsForTest(ctx context.Context, tx pgx.Tx, login, thread, project string) error {
	read := newInboxReadThreads()
	read.threads, read.projects[thread] = []string{thread}, project
	return lockInboxThreads(ctx, tx, login, read)
}
