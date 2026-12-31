package core

import (
	"context"

	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type mergeBotJournalReads interface {
	DayMergeJournal(context.Context, string, time.Time) ([]mergebot.MergeAction, error)
	StagingMembers(context.Context, string, []uuid.UUID) ([]mergebot.Member, error)
}
