package lists

import (
	"context"

	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	apiissues "github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/apiform"
)

// refuseListingFilterAtCut refuses a listing at a cut that sends a filter the records at the cut
// cannot evaluate (apiform.RefuseAtCut): route_status reads the route roster now, and pinned
func refuseListingFilterAtCut(w http.ResponseWriter, r *http.Request) bool {
	return core.RefuseAtCut(w, r,
		apiform.RefuseAtCut(r, "route_status", "the route roster keeps no history, so a listing at a past time cannot filter by route_status"),
		apiform.RefuseAtCut(r, "pinned", "the pins of a person keeps no history, so a listing at a past time cannot filter by pinned"))
}

func (s *Server) issueSummariesAtTheCut(ctx context.Context, issues []*displaymodel.IssueSummary, at func(index int) string) error {
	keys := make([]string, len(issues))
	for index, issue := range issues {
		keys[index] = issue.Key
	}
	tasks, err := apiissues.Of(s.Server).TasksAtTheCut(ctx, keys)
	if err != nil {
		return err
	}
	for index, issue := range issues {
		place := at(index)
		if counted, ok := tasks[issue.Key]; ok {
			issue.Progress.Tasks = counted
		}
		asof.LeaveOutReach(ctx, issue.Route, place)
		if apiissues.IssueClaimSession(issue.Claim) != "" {
			asof.LeaveOut(ctx, place+"/claim_liveness")
		}
		if issue.Components.Mode == "explicit" {
			asof.LeaveOut(ctx, place+"/components/ids", place+"/components/unknown")
		}
	}
	return nil
}
