package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/going-lines", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightOwnForAPI,
		Resource: "going-lines", Kind: core.KindComputationForAPI, NoRequestKey: true,
		Description: "Name the first line of the command bar for the words a person typed: search when they name a thing " +
			"to find, ask when they ask a question, do when they ask to change what Dispatch holds, and file when they ask " +
			"only for new issues. An issue key alone is search with no decision. Other words cost two typed-decision calls, " +
			"made at the same time and no chat-model call: the questions the change planner asks first, and one that tells " +
			"a question from a search. The server keeps no cache and no budget for them, so a page asks only after a pause " +
			"in typing, and never twice for the same words. When the decisions give no answer within 500 ms the line is " +
			"ask and decided is false. context is the page, as a command-bar run takes it. It writes nothing.",
		Going:   goingapi.Declared{Row: "Name the first line of the command bar", Example: "use Search as the first line of the bar"},
		Handler: (&server{Server: s}).postGoingLine,
		Body:    core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: goingLineInput{}},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: goingLine{}},
		Scope:   core.ScopeDeploymentForAPI,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, goingWordsBlankRefusal, core.ValuePastBoundRefusal, bodyProjectMalformedRefusal,
		},
	}
})
