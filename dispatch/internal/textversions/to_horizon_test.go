package textversions

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/textversions/filltest/passloop"
	"github.com/cybermonklabs/legion/dispatch/internal/versions"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

var (
	ruleTypes = currentRules.types
	askTypes  = currentRules.askTypes
)

func FillToHorizon(ctx context.Context, db *store.Store, horizon *events.Horizon, form versions.Form) error {
	wall := clock.Real()
	return NewFiller(db.Pool, horizon, wall, wall.Sleep, db.TextVersionsReachMargin, form).toHorizon(ctx)
}

func (f *filler) toHorizon(ctx context.Context) error {
	return passloop.ToHorizon(ctx, f, f.clock)
}
