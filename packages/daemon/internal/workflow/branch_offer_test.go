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

func TestAnImplementingTasksMergerAndRetroCanOpenItsWorkingCopy(t *testing.T) {
	stored := textPlan(textTask{id: "a", roles: []string{"implementer"}}, textTask{id: "b", roles: []string{"implementer"}})
	issue := record.Issue{Key: joinTextKey, DefaultBranch: "main", Repo: "acme/widgets"}
	for _, place := range []string{record.PlaceMerge, record.PlaceRetro} {
		t.Run(place, func(t *testing.T) {
			text := branchOfferText(t, issue, stored, record.TaskPlace{Kind: place})
			if !strings.Contains(text, "legion working-copy --branch legion/"+joinTextKey+".b") {
				t.Fatalf("%s has no command to open its task working copy: %q", place, text)
			}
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
