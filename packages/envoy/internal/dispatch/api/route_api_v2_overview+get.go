package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/activityoverview"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/overview", Auth: authAny, Versions: onlyV2,
		Sight: sightFiltered,
		Read:  readNoHistoryNoted("The Overview reads rows a woken loop keeps; a request writes none of them."),
		Description: "The Overview of one project at one cut: how many issues it holds, how many of them are open, " +
			"done, closed for another reason or of no known state, how many wait on another issue, and how many " +
			"agent sessions are linked to them. project names the project whose issues it reads. to is the UTC " +
			"cut the figures are read through, in RFC 3339, and the present with none. since is the checkpoint " +
			"the lists and the Done, In production and Should move cards start from, in RFC 3339, and a day " +
			"before the cut with none; it is refused where it is not before the cut. " +
			"Every figure carries the claim its sources allow, in the shape the coverage of every other read uses: " +
			"a source that is not current never gives a complete figure, so a figure of an older pass is partial " +
			"and states how old it is; a figure whose source says nothing is unknown, shows no number and says why, " +
			"which is never a count of zero; each gap is stated once; and an issue whose rows name no state counts " +
			"as unknown, never as open or done. The counts come from rows a loop keeps from the issue changes, not " +
			"from a read of its own, so two figures of one answer read one pass.",
		Handler:  s.overview,
		Query:    overviewQuery{},
		Resource: "overview", Kind: kindReport,
		Shape: routeShape{
			Status: http.StatusOK, Response: activityoverview.Overview{},
			NoETag: "Its observed_at is the moment the figures were read through, which moves with each pass of " +
				"the loop that keeps them.",
		},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
