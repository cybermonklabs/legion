package core

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
	"github.com/cybermonklabs/legion/dispatch/internal/mergebot/mergebotstore"
)

// MergeBotFirstReadinessReads are the merge bot records that merge-bot-check reads under /api/internal:
// first readiness of pull requests, and the first group and active stagings at a report start.
type MergeBotFirstReadinessReads interface {
	FirstGroupAt(context.Context, string) (*time.Time, error)
	FirstReadiness(context.Context, string, []int) ([]mergebotstore.FirstReadiness, error)
	ActiveStagingsAt(context.Context, string, time.Time) ([]mergebot.Staging, error)
}
