package access

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	found, sees, err := core.ReadCallerRow(ctx, q, routing.ProjectPathIssue, path, viewer)
	if err != nil || found && sees {
		return ctx, err
	}
	if access.SeesEveryRow(viewer) {
		return ctx, core.IssueNotFoundV2(path.PathValue("key"))
	}
	code, message := SightNotFound(routing.ProjectPathIssue, nil)
	return ctx, core.Errorf(code, "%s", message)
}

// QueueSeen is the test of SeenIssueV2 for a read of an issue, a document or an ask in the first
// batch of its snapshot. missing refuses a row that is not there to a caller who may see every row,
// and an ask to every caller; with nil, the list of such a row is empty. seen is given what the
// caller may see. A read at a past time takes no snapshot, so what the gate decided of the row stands
// for it. For a route whose row says SightInSnapshot it is the gate's own test, in the gate's words:
// the request answers by this viewer from then on, and a yes about the row that the path names lets
// the route answer.
func QueueSeen(ctx context.Context, b *pgx.Batch, of core.ProjectPath, path core.PathValues, missing error, seen func(model.Viewer)) error {
	_, past := asof.CutFrom(ctx)
	return core.QueueSightNow(ctx, b, of, path, func(viewer model.Viewer, found, sees bool) error {
		if !past {
			seen(viewer)
		}
		question, refuseShort := sightQuestionOf(ctx), core.UnknownPrefixOf(ctx)
		var refusal error
		switch {
		case sees, past && found:
		case !past && refuseShort != nil:
			refusal = refuseShort()
		case past, access.SeesEveryRow(viewer), of == core.ProjectPathAskForAPI:
			refusal = missing
		default:
			code, message := SightNotFound(of, question.idsOf())
			refusal = core.Errorf(code, "%s", message)
		}
		question.answered(ctx, of, path, viewer, refusal)
		return refusal
	})
}
