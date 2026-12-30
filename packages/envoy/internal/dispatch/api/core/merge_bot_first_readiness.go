package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

type mergeBotFirstReadinessReads interface {
	FirstReadiness(context.Context, string, []int) (*time.Time, []mergebotstore.FirstReadiness, error)
	ActiveStagingsAt(context.Context, string, time.Time) ([]mergebot.Staging, error)
}
