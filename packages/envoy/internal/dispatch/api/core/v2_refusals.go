package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	earlierPageRefusedRefusal = apicode.Refusal{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused}
	deletedSinceReadRefusal   = apicode.Refusal{Condition: apicode.DeletedSinceRead, Code: apicode.DocumentDeletedSinceRead}
	deleteCountNotReadRefusal = apicode.Refusal{Condition: apicode.DeleteCountAboveDocument, Code: apicode.DeleteCountNotRead}
	RoleDocumentNameRefusal   = apicode.Refusal{Condition: apicode.RoleDocumentName, Code: apicode.ArtifactRoleName}
)

// StaleContentRefusals adds the refusals of a write of a caller's content whose delete_count is
// not the document's: an earlier page's, a count below the document's and a count above it.
func StaleContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, earlierPageRefusedRefusal, deletedSinceReadRefusal, deleteCountNotReadRefusal)
}

func DocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentRefusals(RetiredWriteRefusals(more...)...)
}
