package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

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
