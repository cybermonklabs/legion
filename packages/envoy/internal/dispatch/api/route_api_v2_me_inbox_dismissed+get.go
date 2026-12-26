package api

import (
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type dismissedInboxQuery struct {
	Kind     string  `query:"kind"`
	Issue    string  `query:"issue"`
	Artifact string  `query:"artifact"`
	Cursor   *string `query:"cursor"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/inbox/dismissed", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  declaredRead("GET /api/v1/me/replies"),
		Description: "The caller's dismissed Reply and Agent threads in Done (the person scope), newest dismissal first. " +
			"kind accepts reply (the default), agent, or reply,agent. issue or artifact narrows to one owner. " +
			"The page contains up to 200 rows. Pass the answer's next_cursor as cursor to read the next page. " +
			"A muted dismissal carries muted: true, including an ask that has since been assigned to the caller. " +
			"The rows, as_of, total and next_cursor have the shape of GET /api/v1/me/replies with state=dismissed.",
		Handler:  s.listDismissedInbox,
		Resource: "dismissed", Kind: kindReport,
		Query: dismissedInboxQuery{},
		Shape: routeShape{
			Status: http.StatusOK, Response: displaymodel.MyRepliesResponse{},
			NoETag: "as_of is the time of the snapshot readMyReplies reads in.",
		},
		OAuthScopes: routeScopeSet{model.ScopePerson},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.QueryOwnersConflict, Code: apicode.InvalidQuery},
			{Condition: apicode.PositionMalformed, Code: apicode.InvalidQuery},
		},
	}
})

func (s *server) listDismissedInbox(w http.ResponseWriter, r *http.Request) {
	query := v2Query[dismissedInboxQuery](r)
	s.listMyRepliesInState(w, r, url.Values{
		"kind":     {query.Kind},
		"issue":    {query.Issue},
		"artifact": {query.Artifact},
		"cursor":   {deref(query.Cursor)},
	}, myRepliesStateDismissed)
}
