package access

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// SeenIssueV2 reads again, in the snapshot of q, what the caller of a request may see, and refuses
// the issue that its path names where it is not there or the caller may not see it, in the words of
// the sight gate for a caller whom the gate refuses. The context that it returns holds what they may
// see, for the reads that follow in q.
func SeenIssueV2(ctx context.Context, q store.Queryer, path core.PathValues) (context.Context, error) {
	ctx, viewer, err := core.SnapshotViewerOf(ctx, q)
	if err != nil {
		return ctx, err
	}
	found, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathIssueForAPI, path, viewer)
	if err != nil || found && sees {
		return ctx, err
	}
	if access.SeesEveryRow(viewer) {
		return ctx, core.IssueNotFoundV2(path.PathValue("key"))
	}
	code, message := SightNotFound(core.ProjectPathIssueForAPI, nil)
	return ctx, core.Errorf(code, "%s", message)
}
