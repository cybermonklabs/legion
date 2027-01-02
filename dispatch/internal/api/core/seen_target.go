package core

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/access"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func ReadAskSeen(ctx context.Context, q Queryer, id string, viewer model.Viewer) (bool, bool, error) {
	defer AuthTimeOf(ctx).Span()()
	return ScanSeen(q.QueryRow(ctx, seenAskStatement, id, access.VisibilityArgument(viewer)), "the ask "+id)
}

// NoThreadText is what a mark's route says of a thread that is not there for its caller.
func NoThreadText(id string) string {
	return "no ask, root comment or root message has the id " + id
}
