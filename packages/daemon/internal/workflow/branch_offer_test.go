package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

func TestTheDefaultPlannerGetsNoBranchPreparationOffer(t *testing.T) {
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"default": "planner implementer"}, textTask{id: "default"})
	stored.Version.Source, stored.Version.Version = record.PlanSourceDefault, 0
	w := walkOfTask(issue.Key, stored, stored.Tasks[0])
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

func TestAnOwnMergeKeepsTheIssueBranchDeletedUntilTheNextChange(t *testing.T) {
	const body = "Continue root. Issue: LEGION-208. Phase: implementing. Task: a. Step 1 of 1: implementer."
	const copyLine = "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n"
	const preparation = "Run `legion working-copy --branch legion/LEGION-208 --from <revision>`"
	issue := record.Issue{Key: joinTextKey, Generation: 1, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"a": "implementer"}, textTask{id: "a"})
	given, err := UpgradeSavedBranchPreparation(t.Context(), nil, nil, strings.EqualFold, issue, stored, "a", stepPlace(1), nil, copyLine+body)
	if err != nil {
		t.Fatal(err)
	}
	hasPrefix(t, "implementer before own merge", given, copyLine+preparation)

	merged := &record.PullRequest{Repo: "acme/widgets", Branch: "legion/LEGION-208", State: record.PullRequestMerged}
	resumed, err := UpgradeSavedBranchPreparation(t.Context(), nil, nil, strings.EqualFold, issue, stored, "a", stepPlace(1), merged, given)
	if err != nil {
		t.Fatal(err)
	}
	if resumed != copyLine+body {
		t.Fatalf("implementer after own merge got %q, want the saved brief without the creation offer", resumed)
	}

	issue.NextChange = issue.Generation
	next, err := UpgradeSavedBranchPreparation(t.Context(), nil, nil, strings.EqualFold, issue, stored, "a", stepPlace(1), merged, resumed)
	if err != nil {
		t.Fatal(err)
	}
	if next != given {
		t.Fatalf("implementer on the next change got %q, want the creation offer back", next)
	}
}

func TestAReadOnlyDependentGetsTheProtectedRevisionEvenWithoutAMergerRun(t *testing.T) {
	t.Parallel()
	const revision = "125cf21465d442b478990c0920819a56e0035baf"
	for _, tc := range []struct {
		base string
		want bool
	}{{"main", true}, {"release", false}} {
		t.Run(tc.base, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), textEngine()
			issue := stepRoot(t, pool, phase.Step)
			merge := record.TaskPlace{Kind: record.PlaceMerge}
			seedTasks(t, pool, issue.Key, issue.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, merges: true, state: record.TaskDone, place: merge},
				planTask{id: "b", steps: []string{"audit"}, agents: []claim.Agent{"audit"}, needs: []string{"a"}, doesNotMerge: true, state: record.TaskRunning, place: stepPlace(1)})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
			})
			seedTaskPRs(t, pool, issue.Key, "a")
			pr := pullRequestsOf(t, pool, issue.Key)[44]
			pr.Base, pr.State, pr.MergeSHA, pr.MergedAsOwn = tc.base, record.PullRequestMerged, revision, true
			seedPR(t, pool, pr)
			onTask(t, pool, engine, issue.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				a, _ := s.plan.TaskOf("a")
				if _, ran, err := engine.store.PullRequestRowOfLatestRun(ctx, tx, a.ID, merge); err != nil || ran {
					t.Fatalf("the early delivery has a merger run or unreadable state: ran=%t, err=%v", ran, err)
				}
				at, err := engine.standingPart(ctx, tx, s, nil, taskPull{})
				if err != nil {
					return err
				}
				brief := startTaskOf(record.WaitedStart{StartPull: record.PullRequestSnapshot{Known: true}}, s.issue, at)
				if !strings.Contains(brief, "read-only inspection") || strings.Contains(brief, "Pull request:") {
					t.Fatalf("the dependent did not receive its read-only brief without a pull request: %q", brief)
				}
				if strings.Contains(brief, "a at `"+revision+"`") != tc.want || strings.Contains(brief, "a at `"+pr.HeadSHA+"`") {
					t.Fatalf("dependent brief after the write to %s = %q", tc.base, brief)
				}
				if strings.Contains(brief, "give `report` as JSON text") {
					t.Fatalf("the brief told the non-attesting reader to submit a report: %q", brief)
				}
				return nil
			})
		})
	}
}

func branchOfferText(t *testing.T, issue record.Issue, stored *record.StoredPlan, place record.TaskPlace) string {
	t.Helper()
	w := walkOfTask(issue.Key, stored, stored.Tasks[1])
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
