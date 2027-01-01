package issues

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

// refuseListingFilterAtCut refuses a listing at a cut that sends a filter the records at the cut
// cannot evaluate (apiform.RefuseAtCut): route_status reads the route roster now, and pinned
func refuseListingFilterAtCut(w http.ResponseWriter, r *http.Request) bool {
	return core.RefuseAtCut(w, r,
		apiform.RefuseAtCut(r, "route_status", "the route roster keeps no history, so a listing at a past time cannot filter by route_status"),
		apiform.RefuseAtCut(r, "pinned", "the pins of a person keeps no history, so a listing at a past time cannot filter by pinned"))
}

func (s *Server) issueAtTheCut(ctx context.Context, read *IssueDetail, trees bool) error {
	asof.LeaveOut(ctx, "/design_gates", "/"+model.ReferencedByCountKey, "/conversation_nodes")
	asof.LeaveOut(ctx, "/pull_request")
	asof.LeaveOut(ctx, "/plan_needs", "/plan_needed_by")
	child := asof.ElementsOf("/children")
	for index := range read.Children {
		asof.LeaveOut(ctx, child(index)+"/plan_needs")
	}
	asof.LeaveOutReach(ctx, read.Route, "")
	if IssueClaimSession(read.Claim) != "" {
		asof.LeaveOut(ctx, "/holder_state", "/last_seen", "/takeable_at")
	}
	if read.Components.Mode == "explicit" {
		asof.LeaveOut(ctx, "/components/ids", "/components/unknown")
	}
	tasks, err := s.TasksAtTheCut(ctx, []string{read.Key})
	if err != nil {
		return err
	}
	if counted, ok := tasks[read.Key]; ok {
		read.Progress.Tasks = counted
	}
	asks := make([]model.Ask, len(read.OpenAsks))
	for index := range read.OpenAsks {
		asks[index] = read.OpenAsks[index].Ask
	}
	artifact := asof.ElementsOf("/artifacts")
	for index := range read.Artifacts {
		if approval := read.Artifacts[index].Approval; approval != nil {
			documentkit.ApprovalAtTheCut(ctx, &approval.ArtifactApproval, artifact(index))
		}
	}
	documentkit.ApprovalGateAtTheCut(ctx, read.ApprovalGate, "")
	return s.AskReads().LeaveOut(ctx, asks, asof.ElementsOf("/open_asks"), trees)
}
