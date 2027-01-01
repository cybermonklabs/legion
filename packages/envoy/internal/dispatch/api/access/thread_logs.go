package access

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SeenIssueV2 reads again, in the snapshot of q, what the caller of a request may see, and refuses
// the issue with the key where it is not there or the caller may not see it, in the words of the
// sight gate for a caller whom the gate refuses. The context that it returns holds what they may
// see, for the reads that follow in q.
func SeenIssueV2(ctx context.Context, q store.Queryer, key string) (context.Context, error) {
	ctx, viewer, err := core.SnapshotViewerOf(ctx, q)
	if err != nil {
		return ctx, err
	}
	found, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathIssueForAPI, core.StepPath{"key": key}, viewer)
	if err != nil || found && sees {
		return ctx, err
	}
	if access.SeesEveryRow(viewer) {
		return ctx, core.IssueNotFoundV2(key)
	}
	code, message := SightNotFound(core.ProjectPathIssueForAPI, nil)
	return ctx, core.Errorf(code, "%s", message)
}
