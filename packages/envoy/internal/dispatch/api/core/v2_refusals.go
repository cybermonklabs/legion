package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	EarlierPageRefusedRefusal = apicode.Refusal{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused}
	DeletedSinceReadRefusal   = apicode.Refusal{Condition: apicode.DeletedSinceRead, Code: apicode.DocumentDeletedSinceRead}
	DeleteCountNotReadRefusal = apicode.Refusal{Condition: apicode.DeleteCountAboveDocument, Code: apicode.DeleteCountNotRead}
	RoleDocumentNameRefusal   = apicode.Refusal{Condition: apicode.RoleDocumentName, Code: apicode.ArtifactRoleName}
)

func DocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentRefusals(RetiredWriteRefusals(more...)...)
}
