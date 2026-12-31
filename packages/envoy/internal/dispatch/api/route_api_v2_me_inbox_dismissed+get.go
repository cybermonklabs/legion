package api

import (
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type dismissedInboxQuery struct {
	Kind     string  `query:"kind"`
	Issue    string  `query:"issue"`
	Artifact string  `query:"artifact"`
	Cursor   *string `query:"cursor"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/inbox/dismissed", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  s.DeclaredRead("GET /api/v1/me/replies"),
		Description: "The caller's dismissed Reply and Agent threads in Done (the person scope), newest dismissal first. " +
			"kind accepts reply (the default), agent, or reply,agent. issue or artifact narrows to one owner. " +
			"The page contains up to 200 rows. Pass the answer's next_cursor as cursor to read the next page. " +
			"A muted dismissal carries muted: true, including an ask that has since been assigned to the caller. " +
			"The rows, as_of, total and next_cursor have the shape of GET /api/v1/me/replies with state=dismissed.",
		Handler:  (&server{Server: s}).listDismissedInbox,
		Resource: "dismissed", Kind: core.KindReportForAPI,
		Query: dismissedInboxQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: displaymodel.MyRepliesResponse{},
			NoETag: "as_of is the time of the snapshot readMyReplies reads in.",
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.QueryOwnersConflict, Code: apicode.InvalidQuery},
			{Condition: apicode.PositionMalformed, Code: apicode.InvalidQuery},
		},
	}
})

func (s *server) listDismissedInbox(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[dismissedInboxQuery](r)
	(&apiinbox.Server{Server: s.Server}).ListMyRepliesInState(w, r, url.Values{
		"kind":     {query.Kind},
		"issue":    {query.Issue},
		"artifact": {query.Artifact},
		"cursor":   {core.Deref(query.Cursor)},
	}, apiinbox.MyRepliesStateDismissed)
}
