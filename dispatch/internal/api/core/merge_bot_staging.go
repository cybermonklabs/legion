package core

import (
	"context"

	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
)

type MergeBotStagingReads interface {
	DayStagings(context.Context, string, time.Time) ([]mergebot.Staging, error)
	DayStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error)
	DayEndedStagings(context.Context, string, time.Time) ([]mergebot.Staging, error)
	DayEndedStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error)
	BuildEvents(context.Context, string, uuid.UUID, int) ([]mergebot.BuildEvent, error)
	MainBuildIntents(context.Context, string, uuid.UUID) ([]mergebot.BuildEvent, error)
}
