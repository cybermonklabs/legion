package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/access/list", Caller: core.CallerRule{Kind: core.CallerAccessAccountForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI, Scope: core.ScopeNoWriteForAPI, NoRequestKey: true,
		Description: "Ask for the numbered list of who may see which project, which a service that decides the same as Dispatch follows. " +
			"The question names a random challenge and the signed record of the list that the service applied last. " +
			"The answer is signed over the challenge, the list's number and hash, and how long to wait until the next question. " +
			"It brings the list, gzipped, only where the question's record has another hash. " +
			"It says what the database held after the question arrived. Only a verified service-account token whose " +
			"subject and issuer an entry of DISPATCH_ACCESS_ACCOUNTS names asks for it. When any service-account " +
			"list is set, a service token not listed for this route is 401 UNAUTHORIZED. Other callers receive " +
			"403 ACCESS_ACCOUNT_REQUIRED. While a transaction that changes who may see a project stays open, the answer is " +
			"503 ACCESS_LIST_LOCKED. A Dispatch that keeps no list, since it lacks NATS, DISPATCH_ACCESS_LIST_KEY or " +
			"ENVOY_MACHINE_ID, answers 503 ACCESS_LIST_UNAVAILABLE, and so does a server that is stopping.",
		Handler:  (&server{Server: s}).askForAccessList,
		Resource: "access-list", Kind: core.KindComputationForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: accessListQuestion{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: accessListAnswer{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.AccessAccountRefusal,
			{Condition: apicode.AccessListChallenge, Code: apicode.InvalidBody},
			{Condition: apicode.AccessListHeld, Code: apicode.AccessListLocked},
			{Condition: apicode.AccessListNotAnswered, Code: apicode.AccessListUnavailable}},
	}
})
