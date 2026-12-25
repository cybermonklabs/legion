package projection

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAVerifyingIssueUnderAParkedTreeReadsItsHeldWord(t *testing.T) {
	expired := projectedAt.Add(-time.Hour)
	parkedRoot := treeRoot("LEGION-100", "backlog", phase.Admitted)
	parkedRoot.LingerUntil = &expired
	child := treeMember("LEGION-101", "LEGION-100", "LEGION-100", "testing", phase.Verifying)
	store := projectionStore{issues: []record.Issue{parkedRoot, child}}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	want := &api.WhyView{State: api.WhyUnlisted,
		Reason: "Its tree is parked: LEGION-100 stands in backlog or icebox, and the daemon starts no issue of that tree until that root is put back at todo."}
	if why := got.Issues["LEGION-101"].Why; why == nil || *why != *want {
		t.Errorf("LEGION-101's why = %+v, want %+v", got.Issues["LEGION-101"].Why, want)
	}
}

func TestAVerifyingIssueOfATreeWhoseRootWaitsForItsMergeReadReadsItsHeldWord(t *testing.T) {
	lingering := projectedAt.Add(time.Hour)
	for _, tc := range []struct {
		name      string
		status    string
		mergeRead bool
		want      string
	}{
		{name: "a root whose request waits for its merge read", status: "todo", mergeRead: true,
			want: "Its tree's root, LEGION-100, has a request for new work that waits for the daemon's read of its earlier merge, " +
				"and the daemon starts no issue of that tree until that read places the root, or, where Legion cannot tell whether that merge happened, until a person ends the wait."},
		{name: "a closed root whose linger runs", status: "done",
			want: "Its tree is closed: LEGION-100 has finished, or lingers after leaving the workflow, " +
				"or waits in the line for the promotion that opens its tree again, and the daemon starts no issue of that tree; " +
				"in the last case that root's promotion ends this hold."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := treeRoot("LEGION-100", tc.status, phase.Done)
			root.LingerUntil, root.MergeReadWaits = &lingering, tc.mergeRead
			child := treeMember("LEGION-101", "LEGION-100", "LEGION-100", "testing", phase.Verifying)
			got, err := Project(context.Background(), Inputs{Store: projectionStore{issues: []record.Issue{root, child}},
				Project: "LEGION", Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			want := &api.WhyView{State: api.WhyUnlisted, Reason: tc.want}
			if why := got.Issues["LEGION-101"].Why; why == nil || *why != *want {
				t.Errorf("LEGION-101's why = %+v, want %+v", got.Issues["LEGION-101"].Why, want)
			}
		})
	}
}
