package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

type MergeBotStagingReads interface {
	DayStagings(context.Context, string, time.Time) ([]mergebot.Staging, error)
	DayStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error)
	DayEndedStagings(context.Context, string, time.Time) ([]mergebot.Staging, error)
	DayEndedStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error)
}
