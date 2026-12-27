package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// WriterRetired is the status of a store whose writer this command retired: the project's epoch
// moved and the retirement stands. UpgradeRefused and UpgradeUnknown are the other two statuses
// `legion store retire-writer` prints.
const WriterRetired = "retired"

const (
	retireHoldCondition   = "the project's daemon holds its hold key on this database"
	retireWriterCondition = "the project holds this database's writer gate"
)

const (
	tryRetireHold   = `select pg_try_advisory_xact_lock(hashtextextended('legion.daemon:' || $1::text, 0))`
	tryRetireWriter = `select pg_try_advisory_xact_lock(%d, hashtext($1::text))`
	writeRetirement = `insert into writer_retirements (project, fenced_epoch, retired_at) values ($1, $2, now())`
)

// UpgradeRetirement is what `legion store retire-writer` prints: the fenced epoch of a retired
// writer, the evidence that the project is still live, or why the store could not be written.
// Its field order is the printed key order.
type UpgradeRetirement struct {
	Status      string  `json:"status"`
	Project     string  `json:"project"`
	FencedEpoch int64   `json:"fenced_epoch"`
	Condition   string  `json:"condition"`
	Error       *string `json:"error"`
}

// UpgradeRetirementFailure is the retirement of a store that could not be reached at all: unknown
// with code, no epoch and no condition.
func UpgradeRetirementFailure(project, code string) UpgradeRetirement {
	return UpgradeRetirement{Status: UpgradeUnknown, Project: project, Error: &code}
}

// RetireWriter retires project's writer on the store tx reads and writes, and commits. It takes
// the project's hold key and its leader key exclusively without waiting; either one held is the
// evidence that the project still serves, and the retirement refuses and writes nothing. Otherwise
// it takes the project's next leader epoch, which deposes any pool of that project that outlived
// its daemon, and records the retirement at that epoch, which the writer census reads as the one
// proof that a writer is gone. A project with no leader row is retired at its first epoch.
func RetireWriter(ctx context.Context, tx pgx.Tx, project string) UpgradeRetirement {
	for _, gate := range []struct{ sql, condition string }{
		{tryRetireHold, retireHoldCondition},
		{fmt.Sprintf(tryRetireWriter, pg.NamespaceLeader), retireWriterCondition},
	} {
		var took bool
		if err := tx.QueryRow(ctx, gate.sql, project).Scan(&took); err != nil {
			return retirementUnknown(project, err)
		}
		if !took {
			return UpgradeRetirement{Status: UpgradeRefused, Project: project, Condition: gate.condition}
		}
	}
	epoch, err := pg.TakeEpochTx(ctx, tx, project)
	if err != nil {
		return retirementUnknown(project, err)
	}
	if _, err := tx.Exec(ctx, writeRetirement, project, epoch); err != nil {
		return retirementUnknown(project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return retirementUnknown(project, err)
	}
	return UpgradeRetirement{Status: WriterRetired, Project: project, FencedEpoch: epoch}
}

func retirementUnknown(project string, err error) UpgradeRetirement {
	return UpgradeRetirementFailure(project, UpgradePrecheckErrorCode(err, PrecheckErrorQuery))
}
