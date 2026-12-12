package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/_test/import",
	Auth:        authAny,
	Description: "Test hook: import one artifact of another Dispatch with its source's ids, numbers, authors and dates, each selected version's body checked against its fixed digest and its Markdown derived from the source-to-copy map, unselected bodies absent; answers the import's receipt.",
	Handler:     (*server).importArtifactFixture,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusCreated, Response: fixtureImportReceipt{}, Request: fixtureImportInput{}},
})
