package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// documentPrecondition is the precondition a write of content its caller sent hands the document
// service (the routes declared WritesContent): a copy of client, the content tokens the caller
// named, carrying deleteCount, the count of deletes its body says the content was made at. The
// route's own checks read client alone, never this copy, since a copy that names only the count
// names no token. A nil deleteCount is the write made at 0, which the service reads off a nil count
// as well, so client is handed on as it is.
func documentPrecondition(client *model.EditPrecondition, deleteCount *int64) *model.EditPrecondition {
	if deleteCount == nil {
		return client
	}
	var carried model.EditPrecondition
	if client != nil {
		carried = *client
	}
	carried.DeleteCount = deleteCount
	return &carried
}

// documentDeletesIn is the document artifactID's count of deletes as q reads it, 0 for a document
// never deleted: what a write Dispatch makes itself from the document as it stands names as the
// count it was made at.
func documentDeletesIn(ctx context.Context, q queryer, artifactID string) (int64, error) {
	var deletes int64
	if err := q.QueryRow(ctx, `
		select coalesce(max(delete_count), 0) from artifact_deletions where artifact_id = $1
	`, artifactID).Scan(&deletes); err != nil {
		return 0, fmt.Errorf("read the document's count of deletes: %w", err)
	}
	return deletes, nil
}
