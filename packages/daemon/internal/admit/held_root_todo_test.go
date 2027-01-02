package admit

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func writesOf(t *testing.T, pool *pgxpool.Pool, issue string) []record.StatusWrite {
	t.Helper()
	var writes []record.StatusWrite
	for _, queued := range effects(t, pool) {
		if write, ok := queued.payload.(record.StatusWrite); ok && queued.issue == issue {
			writes = append(writes, write)
		}
	}
	return writes
}

func heldNoticesOf(t *testing.T, pool *pgxpool.Pool, issue string) []record.Notice {
	t.Helper()
	var held []record.Notice
	for _, queued := range effects(t, pool) {
		if notice, ok := queued.payload.(record.Notice); ok && queued.issue == issue && notice.Kind == "held" {
			held = append(held, notice)
		}
	}
	return held
}

func workerStartsOf(t *testing.T, pool *pgxpool.Pool, issue string) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, queued := range effects(t, pool) {
		if start, ok := queued.payload.(record.SuperviseRequest); ok && queued.issue == issue && string(start.Op) == "start" && start.Role != claim.RoleArchitect {
			starts = append(starts, start)
		}
	}
	return starts
}

func queuedWrites(t *testing.T, pool *pgxpool.Pool) []record.StatusWrite {
	t.Helper()
	var writes []record.StatusWrite
	for _, queued := range effects(t, pool) {
		if write, ok := queued.payload.(record.StatusWrite); ok {
			writes = append(writes, write)
		}
	}
	return writes
}

func queuedStarts(t *testing.T, pool *pgxpool.Pool) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, queued := range effects(t, pool) {
		if start, ok := queued.payload.(record.SuperviseRequest); ok && string(start.Op) == "start" {
			starts = append(starts, start)
		}
	}
	return starts
}
