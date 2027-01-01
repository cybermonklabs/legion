package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}/versions/{number}",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "One version of a project's document, file or image, by slug or unambiguous filename, as GET /api/v1/artifacts/{id}/versions/{number} answers it: a document as JSON, a file or an image as its bytes with Content-Disposition: attachment naming the artifact's name, -v<number> before the extension for an older version. With ?download=true every kind answers Content-Disposition: attachment with that name and Cache-Control: private, no-cache, and a document answers its Markdown as text/markdown. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION." +
		" The artifact belongs directly to the project, not to an issue. For a document, ?blocks=true adds " +
		"the stored version's typed blocks to the JSON response. Block byte ranges refer to the Markdown in " +
		"that response.",
	Handler:   func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifactVersion(w, r) },
	Successor: core.DeletedFor(http.MethodGet, "/artifacts/{id}/versions/{number}"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: ArtifactVersionText{}, Params: ArtifactVersionQuery{},
		Opaque:             "a file version answers that file's bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, named by Content-Disposition (serveFileVersion); with download=true a document version answers its Markdown as text/markdown; only a document version read without that parameter carries the JSON above",
		OpaqueContentTypes: []string{"application/octet-stream", "text/markdown"},
	},
})
