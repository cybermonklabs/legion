//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/_test/stored-version",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Test hook: {markdown, yjs_update_v1_b64, task_progress} appends, with no event, a version whose stored markdown is markdown byte for byte and records the issue's task count from the tree it is seeded from (the browser's tree, else the markdown's rendering), or with task_progress uncounted clears that count and leaves its stamp; given a browser's whole Yjs state, it first seeds that tree into the document's empty live tree. Answers {version}." +
		"\n\n" +
		"The seeded tree is read inside the schema. With task_progress counted, the default where it is absent, the hook " +
		"records the count and its stamp in the version's own transaction. With uncounted it counts nothing, before or " +
		"after the insert, and clears the issue's three count columns together, leaving its row of " +
		"issue_task_progress_rules as it stood, so the version stands uncounted until a reconciliation, of this build or " +
		"of an earlier one, counts it by its own rule. Markdown sent with no tree whose rendering the reader cannot read (block HTML, a link " +
		"reference definition, or nesting past its bounds) where the hook counts it, another task_progress, and a tree that does not decode, depends on state it " +
		"does not carry, or is outside the schema are 400 INVALID_BODY. A document whose live tree holds anything is 409 " +
		"PRECONDITION_FAILED. A refusal stores nothing. The hook is a fixture writer: what it stores says nothing of what " +
		"a writer accepts.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).seedStoredVersion(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:      core.RouteShape{Status: http.StatusOK, Response: storedVersionAnswer{}, Request: storedVersionInput{}},
})
