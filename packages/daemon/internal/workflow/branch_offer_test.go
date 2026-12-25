package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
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
			stored.Tasks[0].State = record.TaskDone
			issue := record.Issue{Key: joinTextKey, DefaultBranch: "release/current", Repo: "acme/widgets"}
			text := branchOfferText(t, issue, stored, stepPlace(1))
			if !strings.Contains(text, "legion working-copy --branch legion/"+joinTextKey+".b --from ") || !strings.Contains(text, tc.from) {
				t.Fatalf("branch offer omitted command or starting ref %q: %q", tc.from, text)
			}
			if got := strings.Contains(text, "`object.sha` in the creation response as the first input commit for the merge"); got != (len(tc.needs) != 0) {
				t.Fatalf("the offer's fallback use of the exact created input = %t, want %t: %q", got, len(tc.needs) != 0, text)
			}
		})
	}
}

func TestAFirstPlannerReadsItsImplementingTasksPinnedInputs(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"a": "implementer", "b": "planner implementer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Version.Source = record.PlanSourceOwner
	stored.Tasks[0].State = record.TaskPassed
	stored.Tasks[0].PassedHead = "newer-head-a"
	stored.Tasks[1].JoinedInputs = map[string]string{"a": "head-a", "work:a": "joined-a"}

	text := branchOfferText(t, issue, stored, stepPlace(1))
	body := taskAfterCopyOffer(t, "planner", text,
		"Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n",
		"Use the issue's working copy for read-only inspection.")
	hasPrefix(t, "planner", body, "Continue root. Issue: LEGION-208. Phase: planning. Task: b. Step 1 of 2: planner.")
	holds(t, "planner", text, "Input revisions: a at `head-a`. work:a at `joined-a`.")
	holds(t, "planner", text, `git -C "$LEGION_WORKSPACE" show <revision>`)
	lacks(t, "planner", text, "newer-head-a", "legion/LEGION-208.b", "legion working-copy",
		"workspace add", "git/refs", "Merge each listed commit", "push the result")
}

func TestACustomImplementationStepCanPrepareItsTaskCopy(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"a": "implementer reviewer", "b": "coder implementer reviewer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Version.Source = record.PlanSourceOwner
	stored.Steps["b"][0].Type = plan.TypeImplementation
	stored.Tasks[0].State = record.TaskPassed
	stored.Tasks[1].JoinedInputs = map[string]string{"a": "head-a"}
	text := branchOfferText(t, issue, stored, stepPlace(1))
	taskAfterCopyOffer(t, "coder", text,
		"Working copy: branch legion/LEGION-208.b, directory /work/LEGION-208.b.\n",
		"`legion working-copy --branch legion/LEGION-208.b --from head-a`")
	lacks(t, "coder", text, "read-only inspection")
}

func TestTheFirstStepOfAMergingTaskWithNoImplementerPreparesItsBranch(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"a": "implementer reviewer", "b": "tester reviewer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Version.Source = record.PlanSourceOwner
	stored.Tasks[0].State = record.TaskPassed
	stored.Tasks[1].JoinedInputs = map[string]string{"a": "head-a"}
	tester := branchOfferText(t, issue, stored, stepPlace(1))
	taskAfterCopyOffer(t, "tester", tester,
		"Working copy: branch legion/LEGION-208.b, directory /work/LEGION-208.b.\n",
		"`legion working-copy --branch legion/LEGION-208.b --from head-a`")
	holds(t, "tester", tester, "push the result. If legion/LEGION-208.b has no open pull request, open one with `gh pr create --head legion/LEGION-208.b` in this working copy.")
	lacks(t, "tester", tester, "read-only inspection")
	if strings.Count(tester, "Input revisions:") != 1 {
		t.Errorf("the tester's brief %q names the input revisions %d times, want once", tester, strings.Count(tester, "Input revisions:"))
	}
	reviewer := branchOfferText(t, issue, stored, stepPlace(2))
	holds(t, "reviewer", reviewer, "Input revisions: a at `head-a`.")
	lacks(t, "reviewer", reviewer, "legion working-copy", "gh pr create")
}

func TestThePreparingFirstStepStillGetsTheJoinOfferWithABoundPullRequest(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"a": "implementer reviewer", "b": "tester reviewer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Version.Source = record.PlanSourceOwner
	stored.Tasks[0].State = record.TaskPassed
	stored.Tasks[1].State, stored.Tasks[1].Place = record.TaskRunning, stepPlace(1)
	stored.Tasks[1].JoinedInputs = map[string]string{"a": "head-a"}
	saved := branchOfferText(t, issue, stored, stepPlace(1))

	stored.Tasks[1].JoinAttempt = 2
	stored.Tasks[1].JoinedInputs = map[string]string{"a": "updated-head-a"}
	own := &record.PullRequest{Repo: "acme/widgets", Number: 17, Branch: "legion/LEGION-208.b", State: record.PullRequestOpen}
	given := record.PullRequestSnapshot{Known: true, Repo: own.Repo, Number: own.Number}
	resumed, err := UpgradeSavedBranchPreparation(issue, stored, "b", stepPlace(1), given, own, saved)
	if err != nil {
		t.Fatal(err)
	}
	holds(t, "returning tester", resumed, "`legion working-copy --branch legion/LEGION-208.b --from updated-head-a`")
	holds(t, "returning tester", resumed, "Input revisions: a at `updated-head-a`.")
	holds(t, "returning tester", resumed, "Merge each listed commit the branch does not contain")
}

func TestASavedPreparingBriefTurnsReadOnlyWhenThePlanGainsAnImplementer(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	planOf := func(steps string) *record.StoredPlan {
		stored := wordsPlan(t, map[string]string{"a": "implementer reviewer", "b": steps},
			textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
		stored.Version.Source = record.PlanSourceOwner
		stored.Tasks[0].State = record.TaskPassed
		stored.Tasks[1].State, stored.Tasks[1].Place = record.TaskRunning, stepPlace(1)
		stored.Tasks[1].JoinedInputs = map[string]string{"a": "head-a"}
		return stored
	}
	saved := branchOfferText(t, issue, planOf("tester reviewer"), stepPlace(1))
	holds(t, "the preparing tester's saved brief", saved, "`gh pr create --head legion/LEGION-208.b`")

	queued, err := UpgradeSavedBranchPreparation(issue, planOf("tester implementer reviewer"), "b", stepPlace(1), record.PullRequestSnapshot{Known: true}, nil, saved)
	if err != nil {
		t.Fatal(err)
	}
	holds(t, "the tester once the plan has an implementer", queued, "read-only inspection")
	lacks(t, "the tester once the plan has an implementer", queued, "legion working-copy", "gh pr create")
}

func TestOnANextChangeOnlyTheFirstStepOfAMergingTaskWithNoImplementerIsMarkedToPrepare(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Generation: 1, NextChange: 1, DefaultBranch: "main", Repo: "acme/widgets",
		NextChangeStart: record.Merge{Number: 7, Head: "merged-head", Base: "main"}}
	stored := wordsPlan(t, map[string]string{"a": "implementer reviewer", "b": "tester reviewer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Tasks[1].Branch = ""
	row, _ := stored.TaskOf("b")
	s := scopeOfTask(issue, stored, row, "b")
	s.walk.Place = stepPlace(1)
	want := record.StartAt{Bookmark: "legion/LEGION-208", Base: "main", MergedHead: "merged-head", PreparesBranch: true}
	engine := &Engine{}
	if at, err := engine.startAtOf(t.Context(), nil, s, claim.RoleTester, record.PullRequestSnapshot{Known: true}); err != nil || at == nil || *at != want {
		t.Errorf("the tester's start at step 1 of b = %+v, %v; want %+v", at, err, want)
	}
	s.walk.Place = stepPlace(2)
	if at, err := engine.startAtOf(t.Context(), nil, s, claim.RoleReviewer, record.PullRequestSnapshot{Known: true, Repo: "acme/widgets", Number: 8}); err != nil || at != nil {
		t.Errorf("the reviewer's start at step 2 of b = %+v, %v; want none", at, err)
	}
}

func TestOnANextChangeTheImplementersMarkComesFromThePreparationRule(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Generation: 1, NextChange: 1, DefaultBranch: "main", Repo: "acme/widgets",
		NextChangeStart: record.Merge{Number: 7, Head: "merged-head", Base: "main"}}
	stored := wordsPlan(t, map[string]string{"a": "implementer reviewer", "b": "implementer reviewer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Tasks[1].Branch = ""
	row, _ := stored.TaskOf("b")
	s := scopeOfTask(issue, stored, row, "b")
	s.walk.Place = stepPlace(1)
	want := record.StartAt{Bookmark: "legion/LEGION-208", Base: "main", MergedHead: "merged-head", PreparesBranch: true}
	engine := &Engine{}
	if at, err := engine.startAtOf(t.Context(), nil, s, claim.RoleImplementer, record.PullRequestSnapshot{Known: true}); err != nil || at == nil || *at != want {
		t.Errorf("the implementer's start at step 1 of b = %+v, %v; want %+v", at, err, want)
	}
	s.walk.Place = record.TaskPlace{Kind: record.PlaceMerge}
	legacy := record.StartAt{Bookmark: "legion/LEGION-208", Base: "main", MergedHead: "merged-head"}
	if at, err := engine.startAtOf(t.Context(), nil, s, claim.RoleImplementer, record.PullRequestSnapshot{Known: true}); err != nil || at == nil || *at != legacy {
		t.Errorf("the implementer's start at a place that is no step = %+v, %v; want %+v, the start a saved delivery reads", at, err, legacy)
	}
}

func TestTheDefaultPlannerGetsNoBranchPreparationOffer(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"default": "planner implementer"}, textTask{id: "default"})
	stored.Version.Source, stored.Version.Version = record.PlanSourceDefault, 0
	w := walkOfTask(issue.Key, stored, stored.Tasks[0], "default")
	w.Place = stepPlace(1)
	issue.Phase = record.PhaseAt(w.Line, w.Place, record.TaskRunning)
	told, err := planToldOf(issue, stored, "default", w.Place, record.PullRequestSnapshot{})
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

func TestAnOwnMergeKeepsTheIssueBranchDeletedUntilTheNextChange(t *testing.T) {
	const body = "Continue root. Issue: LEGION-208. Phase: implementing. Task: a. Step 1 of 1: implementer."
	const copyLine = "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n"
	const preparation = "Run `legion working-copy --branch legion/LEGION-208 --from <revision>`"
	issue := record.Issue{Key: joinTextKey, Generation: 1, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"a": "implementer"}, textTask{id: "a"})
	given, err := UpgradeSavedBranchPreparation(issue, stored, "a", stepPlace(1), record.PullRequestSnapshot{Known: true}, nil, copyLine+body)
	if err != nil {
		t.Fatal(err)
	}
	hasPrefix(t, "implementer before own merge", given, copyLine+preparation)

	merged := &record.PullRequest{Repo: "acme/widgets", Branch: "legion/LEGION-208", State: record.PullRequestMerged}
	resumed, err := UpgradeSavedBranchPreparation(issue, stored, "a", stepPlace(1), record.PullRequestSnapshot{Known: true}, merged, given)
	if err != nil {
		t.Fatal(err)
	}
	if resumed != copyLine+body {
		t.Fatalf("implementer after own merge got %q, want the saved brief without the creation offer", resumed)
	}

	issue.NextChange = issue.Generation
	next, err := UpgradeSavedBranchPreparation(issue, stored, "a", stepPlace(1), record.PullRequestSnapshot{Known: true}, merged, resumed)
	if err != nil {
		t.Fatal(err)
	}
	if next != given {
		t.Fatalf("implementer on the next change got %q, want the creation offer back", next)
	}
}

func branchOfferText(t *testing.T, issue record.Issue, stored *record.StoredPlan, place record.TaskPlace) string {
	t.Helper()
	w := walkOfTask(issue.Key, stored, stored.Tasks[1], "b")
	w.Place = place
	issue.Phase = record.PhaseAt(w.Line, w.Place, record.TaskRunning)
	told, err := planToldOf(issue, stored, "b", place, record.PullRequestSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	at, err := standingText(issue, func(name string, _ ghrepo.Repository) string { return "/work/" + name }, w, nil, told, nil)
	if err != nil {
		t.Fatal(err)
	}
	return taskOpening(issue, at) + at.lines
}
