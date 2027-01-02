package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/documents"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/changes", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/artifacts/{id}/changes"),
		Description: "What changed between two stored versions of one document, version_from=<n>&version_to=<m>: " +
			artifactChangesText + " version_from and version_to are both required, each a version number from 1 to " +
			"2147483647 (the largest version number the store holds; another value is 400 INVALID_QUERY), and version_from below " +
			"version_to (400 INVALID_INPUT, also where one of them is missing); a version the document does not have is 404 VERSION_NOT_FOUND, a file or an image 400 INVALID_INPUT, " +
			"and 404 ARTIFACT_NOT_FOUND. Both version numbers are checked for existence first, version_from before " +
			"version_to. Then each version, in that order, must store Markdown: recorded empty Markdown is valid; " +
			"a version that stores a file is 400 INVALID_INPUT naming the version, without a file-store read. " +
			"A version with no Markdown, no bytes and no hash answers as GET of that version does: 500 FILE_MISSING " +
			"with a file store, or 503 FILE_STORE_UNCONFIGURED when no file store is configured. Neither non-Markdown row is compared as empty text. A version " +
			"holding content a newer build wrote, which this build cannot read, is 409 DOC_NEWER_CONTENT.",
		Handler:  (&Server{Server: s}).getArtifactChangesV2,
		Resource: "changes", Kind: routing.KindReport,
		Query: artifactChangesV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: documents.ArtifactChanges{}},
		IDs:   documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal, documentkit.VersionMissingRefusal, core.ValueInvalidRefusal,
			core.DocumentServiceDownRefusal, core.DocumentNewerContentRefusal, core.DocumentPointerBrokenRefusal,
			{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured},
		},
	}
})
