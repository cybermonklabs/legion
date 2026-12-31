package core

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

// MergeBotJournalReads is what the merge journal reads of the merge bot's records.
type MergeBotJournalReads interface {
	DayMergeJournal(context.Context, string, time.Time) ([]mergebot.MergeAction, error)
	StagingMembers(context.Context, string, []uuid.UUID) ([]mergebot.Member, error)
}
