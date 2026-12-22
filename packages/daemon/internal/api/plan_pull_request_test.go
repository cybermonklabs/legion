package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

const pullRequestPlanIssue = "LEGION-208"

func pullRequestPlanHarness(t *testing.T, renames ghrepo.Renames) (*harness, *factRecorder, *statusRecorder, liveClaim) {
	t.Helper()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("register_plan read GitHub: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(github.Close)
	h, facts, statuses := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Tokens = handoffTokens{}
		opts.GitHubAPI = github.URL
		opts.RepositoryRenames = renames
	})
	seedIssueAt(t, h, pullRequestPlanIssue, phase.Admitted)
	row := statuses.issues[pullRequestPlanIssue]
	row.OpenedFor = dispatch.OpenedFor{Repo: "acme/widgets", Number: 41}
	row.Links = []dispatch.IssueLink{{URL: "https://github.com/acme/widgets/issues/41"}, {URL: "https://github.com/acme/widgets/pull/42"}}
	statuses.issues[pullRequestPlanIssue] = row
	statuses.documents = map[string]string{planDoc: pullRequestPlanIssue}
	statuses.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 1}}
	statuses.plans = map[string]dispatch.DocumentVersion{}
	return h, facts, statuses, newLiveClaim(t, h, pullRequestPlanIssue, claim.RoleArchitect)
}

func TestRegisterPlanTakesExistingPullRequestWork(t *testing.T) {
	for _, tc := range []struct {
		name, pull, steps string
	}{
		{"the opened pull request with a reviewer", "ACME/Widgets#41", "reviewer acceptance:owner"},
		{"the opened pull request with a tester and reviewer", "acme/widgets#41", "tester reviewer acceptance:owner"},
		{"the opened pull request with an implementer and reviewer", "acme/widgets#41", "implementer reviewer acceptance:owner"},
		{"a person's linked pull request", "acme/widgets#42", "reviewer acceptance:owner"},
		{"a pull request with no explicit steps", "acme/widgets#41", ""},
		{"a pull request with owner acceptance alone", "acme/widgets#41", "acceptance:owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses, architect := pullRequestPlanHarness(t, ghrepo.Renames{})
			block := taskBlock("a", tc.steps)
			block.Attributes["pull_request"] = tc.pull
			statuses.givePlan(planDoc, 1, block)

			response := registerPlan(h, architect.grant(t), pullRequestPlanIssue, planDoc, 1)
			if response.Code != http.StatusOK {
				t.Fatalf("registration = %d %s, want 200", response.Code, response.Body)
			}
			if slices.Contains(statuses.reads, "issue:"+pullRequestPlanIssue) {
				t.Errorf("register_plan read the Dispatch issue row: %v", statuses.reads)
			}
			got := facts.recorded()
			if len(got) != 1 {
				t.Fatalf("registration applied %d facts, want one", len(got))
			}
			fact, ok := got[0].(intake.PlanGiven)
			if !ok || len(fact.Plan.Tasks) != 1 {
				t.Fatalf("recorded fact = %+v, want a plan with one task", got[0])
			}
			task := fact.Plan.Tasks[0]
			if task.ID != "a" || task.PullRequest.String() != tc.pull || !slices.Equal(plan.Words(task.Steps), strings.Fields(tc.steps)) {
				t.Errorf("task = %+v, want a naming %s with steps %q", task, tc.pull, tc.steps)
			}
		})
	}
}

func TestRegisterPlanRequiresPullRequestWorkInTheIssueRepository(t *testing.T) {
	for _, tc := range []struct {
		name, repo string
		refused    bool
	}{
		{"another repository", "acme/other", true},
		{"the issue repository", "Acme/Widgets", false},
		{"the configured rename partner", "ACME/renamed-widgets", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renames := ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/renamed-widgets"))
			h, facts, statuses, architect := pullRequestPlanHarness(t, renames)
			block := taskBlock("a", "implementer reviewer acceptance:owner")
			block.Attributes["pull_request"] = tc.repo + "#41"
			statuses.givePlan(planDoc, 1, block)
			response := registerPlan(h, architect.grant(t), pullRequestPlanIssue, planDoc, 1)
			if tc.refused {
				assertPlanRefused(t, response, PlanReason{Task: "a", Reason: "task a names the pull request acme/other#41 of the repository acme/other, which is not the issue's, acme/widgets: the issue's pod reads only the issue's repositories."})
				if got := facts.recorded(); len(got) != 0 {
					t.Errorf("registration applied %d facts, want none", len(got))
				}
				return
			}
			if response.Code != http.StatusOK || len(facts.recorded()) != 1 {
				t.Errorf("registration = %d %s with %d facts, want 200 with one fact", response.Code, response.Body, len(facts.recorded()))
			}
		})
	}
}

func TestRegisterPlanBindsAPullRequestToOneTask(t *testing.T) {
	for _, tc := range []struct {
		name, second string
		refused      bool
	}{
		{"one pull request", "ACME/Widgets#41", true},
		{"two pull requests", "acme/widgets#42", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses, architect := pullRequestPlanHarness(t, ghrepo.Renames{})
			a := taskBlock("a", "reviewer")
			a.Attributes["pull_request"] = "acme/widgets#41"
			b := needing(taskBlock("b", "reviewer acceptance:owner"), "a")
			b.Attributes["pull_request"] = tc.second
			statuses.givePlan(planDoc, 1, a, b)
			response := registerPlan(h, architect.grant(t), pullRequestPlanIssue, planDoc, 1)
			if tc.refused {
				assertPlanRefused(t, response, PlanReason{Task: "a", Reason: "tasks a and b name the pull request acme/widgets#41: one pull request binds to one task, until a release in which several tasks share one branch. This release of Legion does not carry it out yet."})
				if got := facts.recorded(); len(got) != 0 {
					t.Errorf("registration applied %d facts, want none", len(got))
				}
				return
			}
			if response.Code != http.StatusOK {
				t.Fatalf("registration = %d %s, want 200", response.Code, response.Body)
			}
			got := facts.recorded()
			if len(got) != 1 {
				t.Fatalf("registration applied %d facts, want one", len(got))
			}
			fact, ok := got[0].(intake.PlanGiven)
			if !ok || len(fact.Plan.Tasks) != 2 || fact.Plan.Tasks[0].PullRequest.String() != "acme/widgets#41" ||
				fact.Plan.Tasks[1].PullRequest.String() != tc.second || !slices.Equal(fact.Plan.Tasks[1].Needs, []string{"a"}) {
				t.Errorf("fact = %+v, want two tasks with their own pull requests and b needing a", got[0])
			}
		})
	}
}
