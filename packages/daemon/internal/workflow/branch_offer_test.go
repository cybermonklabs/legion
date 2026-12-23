package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestBranchOfferUsesTheRecordedStartingRef(t *testing.T) {
	for _, tc := range []struct {
		name, from string
		needs      []string
	}{
		{"issue default branch", "refs/heads/release/current", nil},
		{"pre-attestation need", "refs/heads/legion/" + joinTextKey, []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := textPlan(textTask{id: "a", roles: []string{"implementer"}}, textTask{id: "b", roles: []string{"implementer"}, needs: tc.needs})
			stored.Tasks[0].State = record.TaskDone // This generation has not recorded a passed head.
			issue := record.Issue{Key: joinTextKey, DefaultBranch: "release/current", Repo: "acme/widgets"}
			text := branchOfferText(t, issue, stored, stepPlace(1))
			if !strings.Contains(text, "legion working-copy --branch legion/"+joinTextKey+".b --from ") || !strings.Contains(text, tc.from) {
				t.Fatalf("branch offer omitted command or starting ref %q: %q", tc.from, text)
			}
		})
	}
}

func TestAFirstPlannerPreparesItsImplementingTasksBranchAndInputs(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"a": "implementer", "b": "planner implementer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Version.Source = record.PlanSourceOwner
	stored.Tasks[0].State = record.TaskPassed
	stored.Tasks[1].JoinedInputs = map[string]string{"a": "head-a"}

	text := branchOfferText(t, issue, stored, stepPlace(1))
	body := taskAfterCopyOffer(t, "planner", text,
		"Working copy: branch legion/LEGION-208.b, directory /work/LEGION-208.b.\n",
		"`legion working-copy --branch legion/LEGION-208.b --from head-a`")
	hasPrefix(t, "planner", body, "Continue root. Issue: LEGION-208. Phase: planning. Task: b. Step 1 of 2: planner.")
	holds(t, "planner", body, "Input revisions: a at `head-a`.")
	holds(t, "planner", body, "Merge each listed commit the branch does not contain")
}

func TestTheDefaultPlannerGetsNoBranchPreparationOffer(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"default": "planner implementer"}, textTask{id: "default"})
	stored.Version.Source, stored.Version.Version = record.PlanSourceDefault, 0
	w := walkOfTask(issue.Key, stored, stored.Tasks[0], "default")
	w.Place = stepPlace(1)
	issue.Phase = record.PhaseAt(w.Line, w.Place, record.TaskRunning)
	told, err := planToldOf(issue, stored, "default")
	if err != nil {
		t.Fatal(err)
	}
	at, err := standingText(issue, func(name string, _ ghrepo.Repository) string { return "/work/" + name }, w, nil, told, nil)
	if err != nil {
		t.Fatal(err)
	}
	text := taskOpening(issue, at) + at.lines
	hasPrefix(t, "default planner", text, "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n"+
		"Continue root. Issue: LEGION-208. Phase: planning.")
	lacks(t, "default planner", text, "Input revisions:", "legion working-copy")
}

func TestAnImplementingTasksMergerAndRetroCanOpenItsWorkingCopy(t *testing.T) {
	stored := textPlan(textTask{id: "a", roles: []string{"implementer"}}, textTask{id: "b", roles: []string{"implementer"}})
	issue := record.Issue{Key: joinTextKey, DefaultBranch: "main", Repo: "acme/widgets"}
	for _, place := range []string{record.PlaceMerge, record.PlaceRetro} {
		t.Run(place, func(t *testing.T) {
			text := branchOfferText(t, issue, stored, record.TaskPlace{Kind: place})
			holds(t, place, text, "Open this task's working copy: `(c=$(git ")
			holds(t, place, text, "--name legion-208.b --revision legion/LEGION-208.b")
			lacks(t, place, text, "legion working-copy", "git/refs")
		})
	}
}

func branchOfferText(t *testing.T, issue record.Issue, stored *record.StoredPlan, place record.TaskPlace) string {
	t.Helper()
	w := walkOfTask(issue.Key, stored, stored.Tasks[1], "b")
	w.Place = place
	issue.Phase = record.PhaseAt(w.Line, w.Place, record.TaskRunning)
	told, err := planToldOf(issue, stored, "b")
	if err != nil {
		t.Fatal(err)
	}
	at, err := standingText(issue, func(name string, _ ghrepo.Repository) string { return "/work/" + name }, w, nil, told, nil)
	if err != nil {
		t.Fatal(err)
	}
	return taskOpening(issue, at) + at.lines
}
