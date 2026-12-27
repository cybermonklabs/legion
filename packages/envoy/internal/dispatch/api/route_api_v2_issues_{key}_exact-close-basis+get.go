package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/exact-close-basis", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "Read the close basis under the issue's write lock. The issue's own project daemon uses its proven session, " +
			"or names its session with the shared agent token. A bearer without a proven or named session gets 400 ACTOR_KIND. " +
			"since is required, from zero through the issue's locked last_seq. A later position gets 400 POSITION_INVALID. " +
			"The answer names the issue key, that sequence, and its state (none, offer, or unavailable). Only offer carries a first_guard, " +
			"the same first blocker as a marked close at that sequence. other_exact_activity reports exact-offer activity after since " +
			"through last_seq apart from opening that first blocker. An incomplete or unclassifiable history or an unreadable first " +
			"blocker returns unavailable with a null first_guard. A hidden or missing issue answers 404 ISSUE_NOT_FOUND. The route " +
			"returns 403 EXACT_CLOSE_BASIS_FORBIDDEN when the caller can see the issue but lacks its project daemon's authority.",
		Handler:  s.getIssueExactCloseBasis,
		Resource: "exact-close-basis", Kind: kindSingleton,
		Query: exactCloseBasisQuery{},
		Shape: routeShape{
			Status: http.StatusOK, Response: exactCloseBasisResponse{},
			NoETag: "Each read checks the close basis under the issue's write lock.",
		},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, actingSessionMismatchRefusal,
			{Condition: apicode.ActorSessionRequired, Code: apicode.ActorKind},
			{Condition: apicode.PositionMalformed, Code: apicode.PositionInvalid},
			{Condition: apicode.ExactCloseBasisReaderNotPermitted, Code: apicode.ExactCloseBasisForbidden},
		},
	}
})

type exactCloseBasisQuery struct {
	Since *int `query:"since" required:"true" min:"0"`
}

func (s *server) getIssueExactCloseBasis(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[exactCloseBasisQuery](r)
	if query.Since == nil {
		writeError(w, r, apicode.InvalidQuery, "since is required")
		return
	}
	answer, err := s.readIssueExactCloseBasis(r, *query.Since)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
