package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/source-maps/{file}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightDeploymentForAPI,
		Read:  core.ReadNoHistory,
		Description: "The hidden source map of one chunk of a dashboard build, to any signed-in caller: a browser " +
			"sign-in or a bearer token. {file} is the chunk's file name with .map added, matching " +
			"^[A-Za-z0-9._-]+\\.js\\.map$ (index-<hash>.js.map for the chunk /assets/index-<hash>.js); the map is " +
			"the one a build stored under source-maps/{file} when its server process published it, read from the " +
			"database whichever build this process serves, and its bytes are the JSON the web build wrote, which " +
			"names each source by its path from the repository's root and holds no source text. Content-Type " +
			"application/json, Cache-Control private, no-cache, and an ETag that is the quoted lower-case hex " +
			"SHA-256 of the map's bytes; If-None-Match naming that tag answers 304 and no body. A person adds a map " +
			"in a browser's developer tools at https://<Dispatch>/api/v2/source-maps/<chunk>.js.map, and an agent " +
			"reads one with its own token, through dispatch proxy among other ways. 404 " +
			"SOURCE_MAP_NOT_FOUND for a name that is no chunk's map and for one no build stored. A process reads " +
			"at most 4 maps at once; a read that cannot start within 3 s, and one whose read of the database does " +
			"not end within 3 s, answer 503 SOURCE_MAPS_BUSY with Retry-After: 1.",
		Handler:  (&Server{Server: s}).getSourceMap,
		Resource: "source-maps", Kind: core.KindBytesForAPI, Key: "{file}",
		Shape: core.RouteShape{
			Status:             http.StatusOK,
			Opaque:             "a source map is the JSON the web build wrote (Source Map Revision 3), stored and written as it stands",
			OpaqueContentTypes: []string{"application/json"},
			Also:               []core.RouteAnswer{{Status: http.StatusNotModified}},
		},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, sourceMapMissingRefusal, sourceMapsBusyRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
