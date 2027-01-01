package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Read a document's metadata and current version. " + DocumentRetiredText +
		" At a cut the header comes from the retirement record as it stood then. Writes of a retired document's " +
		"text are refused: 409 DECISIONS_ARE_NODES for an issue's decisions document and 409 DOCUMENT_RETIRED " +
		"for any other, and a refusal carries no such header. A rename writes only the name, and Dispatch " +
		"takes it." +
		"\n\n" +
		"This route returns the artifact's metadata and its versions.\n\n" +
		"Artifact reads and lists, including issue and reference reads, report size for each version. Version " +
		"write responses and events also give size. It is the byte count of a file, image or stored Markdown. " +
		"Metadata reads use the row's length without rendering the Markdown or reading document history.",
	Handler:      func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifact(w, r) },
	Successor:    core.SuccessorIs(http.MethodGet, "/artifacts/{id}"),
	ID:           &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:         core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: AsOfDocumentAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: documentkit.ArtifactRead{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.DocumentFields(""),
})
