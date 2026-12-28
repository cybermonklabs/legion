package projection

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestASlotHolderWhoseNextChangeStartWaitsForItsMergedHeadReadsWaiting(t *testing.T) {
	opened := projectedAt.Add(-2 * time.Hour)
	onNextChange := func(key string, merge record.Merge) record.Issue {
		issue := lineIssue(key, key, "in_progress", phase.Implementing, "A")
		issue.Generation, issue.NextChange, issue.Merge, issue.NextChangeStart = 2, 2, merge, merge
		return issue
	}
	plain := lineIssue("LEGION-803", "LEGION-803", "in_progress", phase.Implementing, "D")
	plain.Generation = 2
	store := projectionStore{
		issues: []record.Issue{
			onNextChange("LEGION-800", record.Merge{}),
			onNextChange("LEGION-801", record.Merge{Number: 41, Base: "main", Repo: "acme/widgets"}),
			onNextChange("LEGION-802", record.Merge{Number: 41, Head: strings.Repeat("a", 40), Base: "main", Repo: "acme/widgets"}),
			plain,
		},
		slots: []record.Slot{
			{Issue: "LEGION-800", Index: 0, AdmittedAt: opened},
			{Issue: "LEGION-801", Index: 1, AdmittedAt: opened},
			{Issue: "LEGION-802", Index: 2, AdmittedAt: opened},
			{Issue: "LEGION-803", Index: 3, AdmittedAt: opened},
		},
		mirror: []record.DispatchIssueRow{eligibleRow("LEGION-800", "in_progress"), eligibleRow("LEGION-801", "in_progress"),
			eligibleRow("LEGION-802", "in_progress"), eligibleRow("LEGION-803", "in_progress")},
	}
	project := func(store projectionStore) api.State {
		t.Helper()
		got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
		if err != nil {
			t.Fatalf("Project: %v", err)
		}
		if want := []string{"LEGION-800", "LEGION-801", "LEGION-802", "LEGION-803"}; !reflect.DeepEqual(got.Admission.Active, want) {
			t.Fatalf("admission.active = %#v, want %#v: each issue holds its slot", got.Admission.Active, want)
		}
		return got
	}

	got := project(store)
	answers := map[string]api.WhyState{"LEGION-801": api.WhyWaiting}
	for key, view := range got.Issues {
		answer, answered := answers[key]
		switch {
		case !answered && view.Why != nil:
			t.Errorf("%s carries why %+v, want none: the record names its head, its start merge names no merge, or it stands on no next change", key, view.Why)
		case !answered:
		case view.Why == nil:
			t.Errorf("%s carries no why, want %s", key, answer)
		case view.Why.State != answer || !strings.Contains(view.Why.Reason, "legion/"+key) || !strings.Contains(view.Why.Reason, "#41"):
			t.Errorf("%s's why = %+v, want %s naming its branch legion/%s and its pull request #41", key, *view.Why, answer, key)
		}
	}
}
