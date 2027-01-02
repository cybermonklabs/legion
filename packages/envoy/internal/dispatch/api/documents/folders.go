package documents

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// FolderV2 is one folder of an issue's documents as the folder routes answer it.
type FolderV2 model.Folder

// FolderRemovalV2 is the answer of DELETE /folders/{id}: the folder as it stood, the folder that its documents and folders
// moved up to (null for the top), and the ids of those folders and documents.
type FolderRemovalV2 struct {
	Folder         FolderV2 `json:"folder"`
	ParentID       *string  `json:"parent_id"`
	MovedFolders   []string `json:"moved_folders" nullable:"false"`
	MovedDocuments []string `json:"moved_documents" nullable:"false"`
}

// ArtifactFolderV2 is the answer of PUT /artifacts/{id}/folder: the folder the document is filed in, null at the top.
type ArtifactFolderV2 struct {
	ArtifactID string  `json:"artifact_id"`
	IssueKey   string  `json:"issue_key"`
	FolderID   *string `json:"folder_id"`
}

type folderListQuery struct {
	core.PageQuery
	Issue string `query:"issue" required:"true"`
}

type createFolderInput struct {
	Issue    string       `json:"issue" required:"true"`
	Name     string       `json:"name" required:"true"`
	ParentID *string      `json:"parent_id"`
	Actor    *model.Actor `json:"actor"`
}

// PatchFolderInput is the body of PATCH /folders/{id}: a field left out keeps its value, and a null parent_id files the
// folder at the top of the list.
type PatchFolderInput struct {
	Name     *string         `json:"name" nullable:"false"`
	ParentID json.RawMessage `json:"parent_id,omitempty"`
	Actor    *model.Actor    `json:"actor"`
}

type placeArtifactInput struct {
	FolderID *string      `json:"folder_id" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

var (
	folderMissingRefusal  = apicode.Refusal{Condition: apicode.FolderMissing, Code: apicode.FolderNotFound}
	folderNameRefusal     = apicode.Refusal{Condition: apicode.FolderNameInvalid, Code: apicode.InvalidFolder}
	folderAddressRefusal  = apicode.Refusal{Condition: apicode.FolderAddressPastBound, Code: apicode.InvalidFolder}
	folderNoDocRefusal    = apicode.Refusal{Condition: apicode.FolderHoldsNoSuchItem, Code: apicode.InvalidFolder}
	folderCycleRefusal    = apicode.Refusal{Condition: apicode.FolderIntoItself, Code: apicode.FolderCycle}
	folderTooDeepRefusal  = apicode.Refusal{Condition: apicode.FolderPastDepth, Code: apicode.FolderTooDeep}
	folderWriteRefusals   = []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueClosedRefusal, core.OwnerBusyRefusal, folderMissingRefusal}
	folderChangeRefusals  = append(append([]apicode.Refusal{}, folderWriteRefusals...), folderNameRefusal, folderCycleRefusal, folderTooDeepRefusal)
	folderPlacedRefusals  = append(append([]apicode.Refusal{}, folderWriteRefusals...), core.DocumentMissingRefusal, folderAddressRefusal, folderNoDocRefusal)
	folderCreatedRefusals = append(append([]apicode.Refusal{}, folderWriteRefusals...), documentkit.IssueMissingRefusal, folderNameRefusal, folderTooDeepRefusal)
)

// MissingFolderV2 is the answer for a folder id that no live folder has, and for one that the caller may not see.
func MissingFolderV2(id string) error {
	return core.Errorf(apicode.FolderNotFound, "no folder has the id %s", id)
}
