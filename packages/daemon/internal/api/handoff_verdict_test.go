package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReviewerReportsAVerdictWhereNoReviewOfGitHubDecides(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name, steps      string
		place            int
		at               phase.Phase
		role             claim.Role
		pullRequest      bool
		verdict, commit  string
		status           int
		code, text, word string
		record           bool
		after            phase.Phase
	}{
		{name: "reviewer without a PR passes", steps: "planner reviewer", place: 2, at: phase.Reviewing, role: claim.RoleReviewer, verdict: "pass", commit: headSHA, status: 200, record: true},
		{name: "reviewer without a verdict", steps: "planner reviewer", place: 2, at: phase.Reviewing, role: claim.RoleReviewer, commit: headSHA, status: 400, code: "STEP_VERDICT_REQUIRED", text: "a step of the role reviewer reports the verdict pass or fail; nothing was recorded", record: true},
		{name: "reviewer without a commit", steps: "planner reviewer", place: 2, at: phase.Reviewing, role: claim.RoleReviewer, verdict: "pass", status: 400, code: "MISSING_FIELD", text: "commit is required", record: true},
		{name: "registered GitHub reviewer cannot report a verdict", steps: "implementer reviewer", place: 2, at: phase.Reviewing, role: claim.RoleReviewer, pullRequest: true, verdict: "pass", commit: headSHA, status: 400, code: "VERDICT_ROLE_FORBIDDEN", record: true},
		{name: "fresh acceptance without a verdict", steps: "implementer acceptance", place: 2, at: phase.Accepting, role: claim.RoleAcceptance, pullRequest: true, commit: headSHA, status: 400, code: "STEP_VERDICT_REQUIRED", text: "a step of the role acceptance reports the verdict pass or fail; nothing was recorded"},
		{name: "fresh acceptance returns its task", steps: "implementer acceptance", place: 2, at: phase.Accepting, role: claim.RoleAcceptance, pullRequest: true, verdict: "fail", commit: headSHA, status: 200, after: phase.Implementing},
		{name: "tester without an implementation needs a commit", steps: "tester acceptance:owner", place: 1, at: phase.Testing, role: claim.RoleTester, verdict: "pass", status: 400, code: "MISSING_FIELD", text: "commit is required", word: "test", record: true},
		{name: "planner without an implementation needs a commit", steps: "planner reviewer", place: 1, at: phase.Planning, role: claim.RolePlanner, status: 400, code: "MISSING_FIELD", text: "commit is required", word: "plan", record: true},
		{name: "default planner needs no commit", at: phase.Planning, role: claim.RolePlanner, status: 200, word: "plan", record: true, after: phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, facts := workflowHarness(t)
			seedIssueAt(t, h, key, tc.at)
			if tc.steps != "" {
				seedOwnerPlan(t, h, key, tc.steps, record.ReportedPlace(tc.place))
			}
			if tc.pullRequest {
				seedPullRequest(t, h, key, headSHA)
			}
			seedEntry(t, h, key, tc.role, 1)
			worker := newLiveClaim(t, h, key, tc.role)
			takeTask(t, h, worker.token, "outbox:77", "the step of "+key, 1, 1)
			req := HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "read the work", Verdict: tc.verdict, Commit: tc.commit}
			if tc.record {
				word := tc.word
				if word == "" {
					word = "review"
				}
				req.HandoffID, req.HandoffVersion = worker.writeHandoff(word, 1), 1
			}
			answer := h.complete(req)
			if tc.status != http.StatusOK {
				if tc.text == "" {
					refused(t, answer, tc.status, tc.code)
				} else {
					assertFailureText(t, answer, tc.status, tc.code, tc.text)
				}
				noOwnerFact(t, facts)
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
				t.Fatalf("completions = %+v", taken)
			}
			if tc.after != "" {
				if got := issuePhaseOf(t, h, key); got != tc.after {
					t.Fatalf("phase = %s, want %s", got, tc.after)
				}
			}
		})
	}
	t.Run("failed reviewer remembers X after the planner reports Y", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "planner reviewer", record.ReportedPlace(2))
		seedEntry(t, h, key, claim.RoleReviewer, 1)
		reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
		takeTask(t, h, reviewer.token, "outbox:77", "review "+key, 1, 1)
		returnTo := 1
		completion(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "the schema is wrong", Verdict: "fail", Commit: commitX,
			ReturnTo: &returnTo, HandoffID: reviewer.writeHandoff("review", 1), HandoffVersion: 1}))
		if got := issuePhaseOf(t, h, key); got != phase.Planning {
			t.Fatalf("phase = %s, want planning", got)
		}
		stepReported(t, h, engine, key, claim.RolePlanner, "", commitY, "plan-2")
		_, next := queuedStart(t, h, key, claim.RoleReviewer)
		namesReviewed(t, "reviewer", next.Task, commitX)
	})
	t.Run("headless tester record and the owner's direct move", func(t *testing.T) {
		t.Parallel()
		h, engine, facts := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "tester acceptance:owner", record.ReportedPlace(1))
		seedEntry(t, h, key, claim.RoleTester, 1)
		tester := newLiveClaim(t, h, key, claim.RoleTester)
		takeTask(t, h, tester.token, "outbox:77", "test "+key, 1, 1)
		assertFailureText(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
			HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}), 400, "MISSING_FIELD", "commit is required")
		noOwnerFact(t, facts)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Commit: commitX,
			HandoffID: tester.writeHandoff("test", 2), HandoffVersion: 2}))
		if got := issuePhaseOf(t, h, key); got != phase.Accepting {
			t.Fatalf("phase = %s, want accepting", got)
		}
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		taken(t, "owner's move", moveBack(h, owner, phase.Testing, 0, ""))
		stepReported(t, h, engine, key, claim.RoleTester, "pass", commitY, "test-3")
		told := ownerStepsOf(t, h, key)
		if len(told) == 0 || told[len(told)-1].Role != claim.RoleAcceptance {
			t.Fatalf("owner notices = %+v", told)
		}
		namesReviewed(t, "acceptance", told[len(told)-1].Reason, commitX)
	})
}
