package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/spec-form", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/artifacts/{id}/spec-form"),
		Description: "Read the form of The Spec in one version of a document, with no side effect: version=N, or the " +
			"latest settled version. " + specFormReadText,
		Handler:  s.getArtifactSpecFormV2,
		Resource: "spec-form", Kind: kindReport,
		Query: specFormV2Query{},
		Shape: routeShape{Status: http.StatusOK, Response: specFormRead{}},
		IDs:   v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, documentDeletedRefusal, artifactNotDocumentRefusal,
			noSettledVersionRefusal, versionMissingRefusal,
		},
	}
})
