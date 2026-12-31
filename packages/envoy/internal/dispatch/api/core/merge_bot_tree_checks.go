package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

type MergeBotTreeCheckReads interface {
	DayTreeChecks(context.Context, string, time.Time) ([]mergebot.TreeCheck, error)
}
