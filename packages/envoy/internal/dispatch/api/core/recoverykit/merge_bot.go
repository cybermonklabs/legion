package recoverykit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type MergeBotRecords interface {
	MergeBotShadowReads
	MergeBotStagingReads
	MergeBotJournalReads
	MergeBotFirstReadinessReads
	TargetReportBatches(context.Context, string, string) ([]mergebot.BuildTargetReportBatch, error)
}
