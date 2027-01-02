package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/agents/{session_id}/artifacts/{slug}",
	Ended:        routing.EndedV1,
	Caller:       routing.Caller{Kind: routing.CallerSignedIn},
	Sight:        routing.SightOpenOnly,
	Description:  "Read an agent's conversation's file or image and its versions by slug. A conversation the caller may not read answers 404 ARTIFACT_NOT_FOUND, as one that holds no such file.",
	Handler:      func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifact(w, r) },
	Successor:    core.SuccessorIs(http.MethodGet, "/agents/{session_id}/artifacts?slug={slug}"),
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route reads the conversation's file or image as it stood at the cut: its name and the versions made by then. One made after the cut, or removed after it, is 404 ARTIFACT_NOT_FOUND: a removal deletes its artifact row."},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: documentkit.ArtifactRead{}, Params: core.AsOfQuery{}},
	AbsentFields: asof.DocumentFields(""),
})
