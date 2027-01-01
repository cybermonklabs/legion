package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type MergeBotRecords interface {
	MergeBotShadowReads
	MergeBotStagingReads
	MergeBotTreeCheckReads
	MergeBotJournalReads
	TargetReportBatches(context.Context, string, string) ([]mergebot.BuildTargetReportBatch, error)
}
