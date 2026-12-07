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

// An issue that holds its slot and whose next change's start waits for the head its last pull
// request merged is not working now, and reads `waiting` with what the start waits for: a head
// that the record names, or that a read of GitHub gives. The condition is the outbox's own: the
// issue stands on a next change (record.OnNextChange), the start at the branch has not run at its
// generation (record.Issue.BranchStartedGeneration), so every start of its roles carries the branch
// (workflow's nextChangeStartAt), and the merge its branch starts from names its pull request and
// no head (record.Issue.NextChangeStart), the record's test of the outbox's startMergedHead. A next
// change whose start merge names no merge, the run it left having merged nothing in the issue's own
// repository, has no head to move the working copy past: its starts carry no start at the branch,
// and no event would end a wait for one, so it reads no wait.
//
// Four slot holders stand on generation 2 in implementing: LEGION-800 on a next change whose record
// holds no merge, LEGION-801 on one whose merge names pull request #41 and no head, LEGION-802 on
// one whose merge names its head, and LEGION-803 on no next change. LEGION-801 reads the wait, its
// sentence naming its pull request; the other three carry no answer, LEGION-800 also once the start
// at the branch has run at generation 2 (MarkBranchStarted's mark).
func TestASlotHolderWhoseNextChangeStartWaitsForItsMergedHeadReadsWaiting(t *testing.T) {
	opened := projectedAt.Add(-2 * time.Hour)
	onNextChange := func(key string, merge record.Merge) record.Issue {
		issue := lineIssue(key, key, "in_progress", phase.Implementing, "A")
		issue.Generation, issue.NextChange, issue.BranchStartedGeneration, issue.Merge, issue.NextChangeStart = 2, 2, 1, merge, merge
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
	answers := map[string]api.WhyView{
		"LEGION-801": {State: api.WhyWaiting,
			Reason: "Its next change's start at legion/LEGION-801 waits for the final head that its last pull request, #41, merged: " +
				"a head that the record names, or that a read of GitHub gives. The record names none."},
	}
	for key, view := range got.Issues {
		answer, answered := answers[key]
		switch {
		case !answered && view.Why != nil:
			t.Errorf("%s carries why %+v, want none: the record names its head, its start merge names no merge, or it stands on no next change", key, view.Why)
		case !answered:
		case view.Why == nil:
			t.Errorf("%s carries no why, want %+v", key, answer)
		case *view.Why != answer:
			t.Errorf("%s's why = %+v, want %+v", key, *view.Why, answer)
		}
	}

	started := store
	started.issues = append([]record.Issue(nil), store.issues...)
	started.issues[0].BranchStartedGeneration = 2
	if why := project(started).Issues["LEGION-800"].Why; why != nil {
		t.Fatalf("LEGION-800's why once the start at the branch ran at generation 2 = %+v, want none", why)
	}
}
