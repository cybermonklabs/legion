package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

type MergeBotShadowReads interface {
	DayGroups(ctx context.Context, repo string, day time.Time) ([]mergebot.Group, error)
	DayQueueReads(ctx context.Context, repo string, day time.Time) ([]mergebot.QueueRead, error)
	OutcomesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.Outcome, error)
	RunCausesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.RunCause, error)
	GroupAtOrBefore(ctx context.Context, repo string, at time.Time, after *time.Time, members []int) (mergebot.Group, bool, error)
	TestedBases(ctx context.Context, repo string, heads []string) (map[string]string, error)
	QueueEntryStart(ctx context.Context, repo string, number int, head string, at time.Time) (time.Time, *time.Time, bool, bool, error)
}
