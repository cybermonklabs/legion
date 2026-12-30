package core

import (
	"context"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type mergeBotJournalReads interface {
	DayMergeJournal(context.Context, string, time.Time) ([]mergebot.MergeAction, error)
}
