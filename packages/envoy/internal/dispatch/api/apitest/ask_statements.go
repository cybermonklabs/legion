//go:build testhooks

package apitest

import (
	"slices"

	"github.com/jackc/pgx/v5"
)

// queuedReads are the statements that queue adds to a batch, without those that bound their time.
func QueuedReads(queue func(b *pgx.Batch)) []*pgx.QueuedQuery {
	var batch pgx.Batch
	queue(&batch)
	return slices.DeleteFunc(batch.QueuedQueries, func(q *pgx.QueuedQuery) bool { return StatementBoundName(q.SQL) != "" })
}

var (
	AskBesideNames  = []string{"events.OpenedEventIDsSQL", "asks.Rewordings", "refs.QueueAskBacklinkCounts", "refs.AskPartRowsStatement"}
	AskHistoryNames = []string{"asks.Edits", "asks.Followers", "asks.Answers", "asks.Reaches"}
)
