package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A reviewer reports a verdict exactly where no review on GitHub can decide its step: the reviewer
// of `planner reviewer`, whose issue has no pull request record, reports pass with its commit and
// is taken, as one HandoffComplete naming the verdict; with no verdict it is refused
// STEP_VERDICT_REQUIRED, and with a verdict and no commit MISSING_FIELD, since a step of the type
// review that reports a verdict sends the commit it read. The reviewer of an issue with an open pull
// request, whose round a review on GitHub settles, is refused a verdict VERDICT_ROLE_FORBIDDEN,
// with the sentence that names every report that carries one. The fresh agent of acceptance
// reports one as before: none is STEP_VERDICT_REQUIRED, and its fail returns its task through the
// route, to the step of the type implementation before it.
//
// In a task with no step of the type implementation every report carries its commit, so the step
// after it has one to read: the tester's report of `tester acceptance:owner` and the planner's of
// `planner reviewer` with no commit are each refused 400 MISSING_FIELD and record no fact. A planner
// of the default steps, on an issue with no pull request record, reports with no commit and is
// taken, as on main. A reviewer's fail at X on `planner reviewer` with no pull request returns the
// work to the planner, and after the planner reports Y the reviewer's next run names X. And a
// tester's record that names no head on `tester acceptance:owner`: its report is refused 400
// MISSING_FIELD and records no fact, its report of the record written again with head X is taken,
// and after the owner's direct move back the acceptance's next owner-step names X.
//
// The controls are p7-review-commit's: stepReportRefusal that takes a tester's or a planner's
// report with no commit in a task with no step of the type implementation fails the two 400 rows
// and the row of the record that names no head; the refusal keyed on the issue's pull request
// record in place of its plan fails the default planner's row; and the reviewed commit cleared
// between the two runs fails the row of the reviewer's fail.
func TestAReviewerReportsAVerdictWhereNoReviewOfGitHubDecides(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name           string
		steps          string
		place          int
		at             phase.Phase
		role           claim.Role
		pullRequest    bool
		verdict        string
		commit         string
		status         int
		code, text     string
		word           string
		handoffRecords bool
		after          phase.Phase
	}{
		{name: "the reviewer with no pull request passes with its commit", steps: "planner reviewer", at: phase.Reviewing, role: claim.RoleReviewer,
			verdict: "pass", commit: headSHA, status: http.StatusOK, handoffRecords: true},
		{name: "the reviewer with no pull request names no verdict", steps: "planner reviewer", at: phase.Reviewing, role: claim.RoleReviewer,
			commit: headSHA, status: http.StatusBadRequest, code: "STEP_VERDICT_REQUIRED",
			text: "a step of the role reviewer reports the verdict pass or fail; nothing was recorded", handoffRecords: true},
		{name: "the reviewer with no pull request names no commit", steps: "planner reviewer", at: phase.Reviewing, role: claim.RoleReviewer,
			verdict: "pass", status: http.StatusBadRequest, code: "MISSING_FIELD", text: "commit is required", handoffRecords: true},
		{name: "the reviewer of an open pull request names a verdict", steps: "implementer reviewer", at: phase.Reviewing, role: claim.RoleReviewer,
			pullRequest: true, verdict: "pass", commit: headSHA, status: http.StatusBadRequest, code: "VERDICT_ROLE_FORBIDDEN",
			text:           "only a tester, a role of the deployment or of the plan, the role acceptance, a reviewer of an issue with no pull request, and the owner in a review step report a verdict",
			handoffRecords: true},
		{name: "the fresh agent of acceptance names no verdict", steps: "implementer acceptance", at: phase.Accepting, role: claim.RoleAcceptance,
			pullRequest: true, commit: headSHA, status: http.StatusBadRequest, code: "STEP_VERDICT_REQUIRED",
			text: "a step of the role acceptance reports the verdict pass or fail; nothing was recorded"},
		{name: "the fresh agent of acceptance fails, which returns its task", steps: "implementer acceptance", at: phase.Accepting, role: claim.RoleAcceptance,
			pullRequest: true, verdict: "fail", commit: headSHA, status: http.StatusOK, after: phase.Implementing},
		{name: "the tester of a task with no implementation step names no commit", steps: "tester acceptance:owner", place: 1, at: phase.Testing,
			role: claim.RoleTester, verdict: "pass", status: http.StatusBadRequest, code: "MISSING_FIELD", text: "commit is required", word: "test",
			handoffRecords: true},
		{name: "the planner of a task with no implementation step names no commit", steps: "planner reviewer", place: 1, at: phase.Planning,
			role: claim.RolePlanner, status: http.StatusBadRequest, code: "MISSING_FIELD", text: "commit is required", word: "plan", handoffRecords: true},
		{name: "a planner of the default steps names no commit", at: phase.Planning, role: claim.RolePlanner, status: http.StatusOK, word: "plan",
			handoffRecords: true, after: phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3})
			seedIssueAt(t, h, key, tc.at)
			if tc.steps != "" {
				place := tc.place
				if place == 0 {
					place = 2
				}
				seedOwnerPlan(t, h, key, tc.steps, stepAt(place))
			}
			if tc.pullRequest {
				seedPullRequest(t, h, key, headSHA)
			}
			seedEntry(t, h, key, tc.role, 1)
			worker := newLiveClaim(t, h, key, tc.role)
			takeTask(t, h, worker.token, "outbox:77", "the step of "+key, 1, 1)
			req := HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "read the work", Verdict: tc.verdict, Commit: tc.commit}
			if tc.handoffRecords {
				word := tc.word
				if word == "" {
					word = "review"
				}
				req.HandoffID, req.HandoffVersion = worker.writeHandoff(word, 1), 1
			}

			answer := h.complete(req)

			if tc.status != http.StatusOK {
				assertFailureText(t, answer, tc.status, tc.code, tc.text)
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("a refused completion recorded %#v, want nothing", got)
				}
				return
			}
			completion(t, answer)
			var taken []intake.HandoffComplete
			for _, fact := range facts.recorded() {
				if completed, ok := fact.(intake.HandoffComplete); ok && completed.Role == tc.role {
					taken = append(taken, completed)
				}
			}
			if len(taken) != 1 || taken[0].Verdict != tc.verdict || taken[0].Commit != tc.commit {
				t.Fatalf("the %s's completions = %+v, want the one, with its verdict and commit", tc.role, taken)
			}
			if tc.after != "" {
				if got := issuePhaseOf(t, h, key); got != tc.after {
					t.Fatalf("%s after the %s's completion stands in %s, want %s", key, tc.role, got, tc.after)
				}
			}
		})
	}

	t.Run("the reviewer with no pull request fails at X, and its next run names X", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Reviewing)
		seedOwnerPlan(t, h, key, "planner reviewer", stepAt(2))
		seedEntry(t, h, key, claim.RoleReviewer, 1)
		reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
		takeTask(t, h, reviewer.token, "outbox:77", "review "+key, 1, 1)
		returnTo := 1
		completion(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "the schema is wrong", Verdict: "fail", Commit: commitX,
			ReturnTo: &returnTo, HandoffID: reviewer.writeHandoff("review", 1), HandoffVersion: 1}))
		if got := issuePhaseOf(t, h, key); got != phase.Planning {
			t.Fatalf("%s after the reviewer's fail stands in %s, want planning", key, got)
		}
		stepReported(t, h, engine, key, claim.RolePlanner, "", commitY, "plan-2")
		_, next := queuedStart(t, h, key, claim.RoleReviewer)
		namesReviewed(t, "reviewer", next.Task, commitX)
	})

	t.Run("the tester's record names no head, then the owner's direct move", func(t *testing.T) {
		t.Parallel()
		h, engine, facts := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Testing)
		seedOwnerPlan(t, h, key, "tester acceptance:owner", stepAt(1))
		seedEntry(t, h, key, claim.RoleTester, 1)
		tester := newLiveClaim(t, h, key, claim.RoleTester)
		takeTask(t, h, tester.token, "outbox:77", "test "+key, 1, 1)
		headless := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
			HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1})
		assertFailureText(t, headless, http.StatusBadRequest, "MISSING_FIELD", "commit is required")
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("the refused report recorded %#v, want nothing", got)
		}
		completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Commit: commitX,
			HandoffID: tester.writeHandoff("test", 2), HandoffVersion: 2}))
		if got := issuePhaseOf(t, h, key); got != phase.Accepting {
			t.Fatalf("%s after the tester's report stands in %s, want accepting", key, got)
		}
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		taken(t, "the owner's direct move", moveBack(h, owner, phase.Testing, 0, ""))
		stepReported(t, h, engine, key, claim.RoleTester, "pass", commitY, "test-3")
		told := ownerStepsOf(t, h, key)
		if len(told) == 0 || told[len(told)-1].Role != claim.RoleAcceptance {
			t.Fatalf("the owner-steps of %s = %+v, want the acceptance's newest", key, told)
		}
		namesReviewed(t, "acceptance", told[len(told)-1].Reason, commitX)
	})
}
