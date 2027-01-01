package documents

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

func DocumentPrecondition(client *model.EditPrecondition, deleteCount *int64) *model.EditPrecondition {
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
