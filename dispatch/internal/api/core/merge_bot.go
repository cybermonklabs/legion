package core

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
)

type MergeBotRecords interface {
	MergeBotShadowReads
	MergeBotStagingReads
	MergeBotJournalReads
	MergeBotFirstReadinessReads
	TargetReportBatches(context.Context, string, string) ([]mergebot.BuildTargetReportBatch, error)
}
