package core

import (
	"context"

	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type MergeBotStagingReads interface {
	DayStagingView(context.Context, string, time.Time, string) ([]mergebot.Staging, []mergebot.StagingLeftTold, error)
	BuildEvents(context.Context, string, uuid.UUID, int) ([]mergebot.BuildEvent, error)
	MainBuildIntents(context.Context, string, uuid.UUID) ([]mergebot.BuildEvent, error)
}
