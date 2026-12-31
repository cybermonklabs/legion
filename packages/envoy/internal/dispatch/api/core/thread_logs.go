package core

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ThreadPosition is the position of a log of an issue's threads.
var ThreadPosition = PositionFieldForAPI{Field: threadpage.PositionField, Type: PositionTimeAndID}

// ThreadList bounds a page of a log of an issue's threads.
var ThreadList = ListBoundsForAPI{Default: contracts.DefaultThreadPageLimit, Max: contracts.MaxThreadPageLimit}

// ThreadLogRefusals are what a log of an issue's threads refuses, and more.
func ThreadLogRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return ListRefusals(append([]apicode.Refusal{
		PositionRefusal, IssueMissingRefusal, {Condition: apicode.ThreadAuthorEmpty, Code: apicode.InvalidQuery},
	}, more...)...)
}

// SeenIssueV2 reads again, in the snapshot of q, what the caller of a request may see, and refuses
// the issue that its path names where it is not there or the caller may not see it, in the words of
// the sight gate for a caller whom the gate refuses. It returns what they may see, which the context
// that it returns holds too, for the reads that follow in q.
func SeenIssueV2(ctx context.Context, q store.Queryer, path PathValues) (context.Context, model.Viewer, error) {
	ctx, viewer, err := SnapshotViewerOf(ctx, q)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	found, sees, err := ReadCallerRow(ctx, q, ProjectPathIssueForAPI, path, viewer)
	if err != nil || found && sees {
		return ctx, viewer, err
	}
	if access.SeesEveryRow(viewer) {
		return ctx, viewer, IssueNotFoundV2(path.PathValue("key"))
	}
	code, message := SightNotFound(ProjectPathIssueForAPI, nil)
	return ctx, viewer, Errorf(code, "%s", message)
}

// ThreadLogText describes a log of an issue's threads. entries says what a thread and an item of the
// log are, filters what its query takes beside the page, the positions and the author, and limit how
// many threads a page holds, as IncludedPageLimitText does.
func ThreadLogText(entries, filters, limit string) string {
	return fmt.Sprintf("%[1]s last_activity_at is the newest time an entry of the thread was written, cut to whole microseconds and "+
		"written in UTC with six fractional digits, such as 2026-11-23T22:34:52.010780Z: a deleted entry counts and an edit does not. "+
		"The threads come newest last activity first, and of two with the same last activity the one with the larger id first. "+
		"Position: %[2]s, each bound <last_activity_at>,<id> as an item gives them. before keeps the threads below that position and "+
		"after those above it, both together a window; a thread written in during a walk moves above it, and one whose newest "+
		"entry is undone moves back down. "+
		"author=<login or session id> keeps the threads that hold an entry of that actor: a login in any case, or a session id exactly; "+
		"an empty author is 400 INVALID_QUERY. %[3]s "+
		"%[4]s {items, total, limit, offset}, total the exact count of the threads that the "+
		"filters and the positions keep. A before or an after that is no such position, and an after above the issue's newest thread "+
		"whatever the filters, are 400 POSITION_INVALID naming the parameter and %[2]s. An after that the log gave can come to "+
		"stand there once its thread moves back down: start again from the top, without after. "+
		"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		entries, threadpage.PositionField, filters, limit)
}
