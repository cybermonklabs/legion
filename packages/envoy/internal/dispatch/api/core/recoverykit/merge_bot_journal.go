package recoverykit

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// MergeBotJournalReads is what the merge journal reads of the merge bot's records.
type MergeBotJournalReads interface {
	DayMergeJournal(context.Context, string, time.Time) ([]mergebot.MergeAction, error)
	StagingMembers(context.Context, string, []uuid.UUID) ([]mergebot.Member, error)
}
