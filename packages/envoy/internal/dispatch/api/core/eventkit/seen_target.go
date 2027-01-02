package eventkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ReadAskSeen(ctx context.Context, q wirekit.Queryer, id string, viewer model.Viewer) (bool, bool, error) {
	defer sightkit.AuthTimeOf(ctx).Span()()
	return sightkit.ScanSeen(q.QueryRow(ctx, sightkit.SeenAskStatement, id, access.VisibilityArgument(viewer)), "the ask "+id)
}

// NoThreadText is what a mark's route says of a thread that is not there for its caller.
func NoThreadText(id string) string {
	return "no ask, root comment or root message has the id " + id
}
