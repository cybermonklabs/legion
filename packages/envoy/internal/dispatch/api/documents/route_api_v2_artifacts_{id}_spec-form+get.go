package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/spec-form", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree},
		Read: core.ReadNoHistory,
		Description: "Read the form of The Spec in one version of a document, with no side effect: version=<n>, or the latest settled version. " +
			specFormText + "version is a version number from 1 to 2147483647 (the largest version number the store holds), and any " +
			"other value is 400 INVALID_QUERY. Without it, a document with no settled version is 409 NO_VERSION. A file or an " +
			"image is 400 INVALID_INPUT, and an id that names no artifact 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactSpecFormV2,
		Resource: "spec-form", Kind: routing.KindReport,
		Query: specFormV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: specFormRead{}},
		IDs:   documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal, core.ValueInvalidRefusal,
			documentkit.VersionMissingRefusal, NoSettledVersionRefusal,
		},
	}
})
