package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

type MergeBotRecords interface {
	MergeBotShadowReads
	MergeBotStagingReads
	MergeBotJournalReads
	TargetReportBatches(context.Context, string, string) ([]mergebot.BuildTargetReportBatch, error)
}
