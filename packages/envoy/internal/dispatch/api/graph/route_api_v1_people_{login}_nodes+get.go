package graph

import (
	"fmt"
	"net/http"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/people/{login}/nodes",
	Caller:     routing.Caller{Kind: routing.CallerPerson},
	Sight:      routing.SightOpenOnly,
	OwnerRules: []store.OwnerRule{store.OwnerJudgesPersonPage},
	Description: "One person's page: what they wrote and what reached them, newest first, read from the node and tuple store: each node whose current authored_by tuple names the person, and each whose delivered_to tuple names a session the server itself proved the person's (an alias_of tuple into the person), each held to the visibility predicate of its own kind and left out while it is gone. A delivery to an agent that the reader may not see puts no node here. Each row carries the node's kind and id, the relations that put it there (authored_by, delivered_to, or both), the first line of its text, when it was written, the dashboard path it opens at, and the node's state and visibility as the store holds them, live and project where it holds no row of the node (author only on its author's own page, since a node reserved for its author is on no other). It lists comments; the lenses, findings, risks and constraints that stand under an issue, each opening that issue's page; and the runs of the command bar (interaction), each titled by the first line of its words and opening nothing, its href empty. It skips a node of a kind it cannot open. A run is listed to the credential that asked it alone, so a person's cookie lists none of what their personal token asked, and the token none of what the cookie asked. A caller that sent Dispatch-Trees: 1 is also given title_tree on each row with a title: the title as the tree a reader is shown. A comment its author edited carries edited_at, and one its author deleted keeps its row with deleted_at and deleted_by and an empty title. " +
		fmt.Sprintf("It takes the login and a page - limit (1-%d, default %d) and offset - and no kind, filter or edge to walk. ", ownhistory.MaxLimit, ownhistory.DefaultLimit) +
		"{person, rows, total, limit, offset}, person being the login trimmed, with its ASCII letters lowered. Needs the person scope, so the deployment's shared token is 403 OAUTH_SCOPE_REQUIRED. A login the store holds no person for is 404 NOT_FOUND, the answer an address nobody holds gets, and so is a person none of whose nodes the reader may see, with the same body, so the answer never says whether that person exists or holds a hidden node. The reader's own login is the one exception, answered 200 with the rows they may see, none where they may see none.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listPersonNodes(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/nodes?person={login}"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: PersonNodes{}, Params: apiaccess.MyAnswersQuery{}},
	Deadline:  personNodesReadBound,
})
