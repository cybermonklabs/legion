package core

import (
	"context"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type MergeBotTreeCheckReads interface {
	DayTreeChecks(context.Context, string, time.Time) ([]mergebot.TreeCheck, error)
}
