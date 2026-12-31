package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type myAnswersWithApprovalQuery struct {
	Limit             int      `query:"limit"`
	Offset            int      `query:"offset"`
	Project           []string `query:"project"`
	Root              string   `query:"root"`
	ThroughToken      string   `query:"through_token"`
	Since             string   `query:"since"`
	Until             string   `query:"until"`
	ApprovalDocuments bool     `query:"approval_documents" description:"When true, include approval document identities with addresses the caller can read."`
}

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/me/answers",
	Caller:     core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:      core.SightUntilPrivateForAPI,
	OwnerRules: []store.OwnerRule{store.OwnerReadsOwnAnswerTokenScopes},
	Description: fmt.Sprintf("The caller's own answers and replies on asks across issues and project documents, newest first: each row is an answer (the ask.answered event's answer, and whether it is still the ask's current one) or a reply, with the ask's question, state, owner and deep link; pages with limit (1-%d, default %d) and offset; {rows, total, limit, offset}.",
		ownhistory.MaxLimit, ownhistory.DefaultLimit) +
		" A row is an answer with current, or a reply. Each row gives the ask's question, kind, state, owner, " +
		"and deep link. An answer row comes from an ask.answered event whose actor is the user named in " +
		fmt.Sprintf("the answer. Restoring an answered block does not add a row. limit is 1 to %d and defaults to %d. ",
			ownhistory.MaxLimit, ownhistory.DefaultLimit) +
		"offset is a non-negative integer. An invalid limit or offset returns 400 INVALID_QUERY." +
		" project is repeatable and matches any named project, standalone project documents included. root names " +
		"an issue and matches it and every issue below it, their documents included; a standalone project document " +
		"has no issue tree. through_token is yes for a recorded agent act, no for the person directly, and any other " +
		"value matches the token name recorded at the act. since and until are inclusive RFC 3339 bounds on the " +
		"recorded write's time; a malformed bound, or since after until, returns 400 INVALID_QUERY. The filters " +
		"combine before the total and the page are read. Issue rows also carry optional project and root keys, " +
		"root being the root of the issue's whole tree even when the filter starts at an intermediate issue. " +
		" approval_documents=true includes approval document identities with addresses the caller can read. " +
		"GET /api/v2/me/answers takes only limit and offset and includes those identities.",
	Handler:   askRoute((*askroutes.Routes).ListMyAnswers),
	Successor: core.SuccessorIs(http.MethodGet, "/me/answers"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: displaymodel.MyAnswersResponse{}, Params: myAnswersWithApprovalQuery{}},
})
