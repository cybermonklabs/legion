package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightOpenOnly,
	Description: "Download one version of an agent's conversation's file or image, as the issue form serves it: its bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, so no upload runs as a script (a browser may still reuse unasked, for up to a year, a copy it stored under a JavaScript type from an earlier release, but not a ?download=true copy, which it asks for again), with Content-Disposition: attachment naming the file's name and -v<number> before the extension for an older version (report-v2.pdf). Successful answers carry Cache-Control: private, no-cache so each use revalidates the request's caller. Answers vary on Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other Vary fields. Caller-bearing errors carry private, no-store unless they already prohibit storage. With ?download=true the answer carries Content-Disposition: attachment with that name. A conversation holds no document, so no version here answers Markdown. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION. A conversation the caller may not read answers 404 ARTIFACT_NOT_FOUND, as one that holds no such file.",
	Handler:     func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifactVersion(w, r) },
	Successor:   core.DeletedFor(http.MethodGet, "/artifacts/{id}/versions/{number}"),
	Read:        routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Params: ArtifactVersionQuery{},
		Opaque:             "a conversation holds files and images alone, so a version is that file's bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, named by Content-Disposition with the file's name (serveFileVersion)",
		OpaqueContentTypes: []string{"application/octet-stream"},
	},
})
