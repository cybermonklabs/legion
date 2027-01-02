package usecases

import (
	"context"
	"log/slog"

	"github.com/cybermonklabs/legion/dispatch/internal/api/search"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// RunSessionTuples drains session tuple marks for the process's lifetime (store.DrainSessionTuplesInBackground), at the pace
// of the key fill while row security is off and nobody is a limited member.
func RunSessionTuples(ctx context.Context, database *store.Store) {
	database.RunSessionTuplesInBackground(ctx, slog.Default(), clock.Real(), search.KeyFillWait)
}
