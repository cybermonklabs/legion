package documents

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/folders", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered,
		Description: fmt.Sprintf("Make a folder among the documents of the issue that issue names, a bearer naming its session "+
			"in actor: at the top of the list, or in the live folder of the same issue that parent_id names. Whoever may "+
			"upload a document to the issue may make its folders. The name is trimmed, and a name that is then empty, "+
			"longer than %[1]d characters or holds a control character is 400 INVALID_FOLDER; two folders may share a "+
			"name. A folder more than %[2]d levels below the top (a folder at the top is level 1) is 409 FOLDER_TOO_DEEP. "+
			"Answers 201 the folder and appends folder.created on the issue, an event that wakes nobody. 404 "+
			"ISSUE_NOT_FOUND for an issue that does not exist or that the caller may not see, 404 FOLDER_NOT_FOUND for a "+
			"parent_id that no live folder of the issue has, 409 ISSUE_CLOSED for a closed issue.", folderNameMax, folderDepthMax),
		Handler:  (&Server{Server: s}).createFolderV2,
		Resource: "folders", Kind: routing.KindCollection, Key: "{id}",
		Body:       routing.RequestBody{Kind: routing.BodyJSON, Type: createFolderInput{}},
		Shape:      core.RouteShape{Status: http.StatusCreated, Response: FolderV2{}},
		Scope:      routing.ScopeProjectInBody,
		KeptAnswer: routing.KeptIssueKey,
		Refusals:   folderCreatedRefusals,
	}
})
