package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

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
