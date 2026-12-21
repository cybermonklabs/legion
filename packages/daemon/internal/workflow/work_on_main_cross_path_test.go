package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C implements, and its reviewer reviews it; C merges, so it works the pull request the issue links
// (worksLinks). C's own pull request merged as the issue's work, so C's own work is on main and no
// review on GitHub decides C's step (githubDecides). A maintainer requests changes on the linked pull
// request at head-6990, and C's reviewer then completes. Two paths tell the reviewer that the request
// decides nothing: the engine's review event (tellRequestOnMain, a cap prompt it enqueues) and the
// workflow core's report of the completion (tellRequestOnMain and tellReviewerOnce, a role message
// its carrier queues, EffectRoleMessage). Both key the tell on one told record
// (attestation-failure-on-main, issue:generation:task:entry:join attempt:pull:head), so the reviewer
// is told exactly once across the two:
//
//   - the engine first: the request, then the completion. The engine tells (one cap prompt); the
//     core's tell at the completion tells nothing more.
//   - the core first, the control that the role-message channel is counted: the linked pull request
//     already holds the request (its decision, as an earlier release recorded it, with no tell), and
//     the completion tells it once, as a role message.
//
// The fault it catches is a told record the engine and the core key apart (another pull request's
// name, another head, another entry), which tells the reviewer the same request twice.
func TestALinkedRejectionOfMergedWorkTellsTheReviewerOnceAcrossTheCoreAndTheEngine(t *testing.T) {
	t.Parallel()
	for _, coreFirst := range []bool{false, true} {
		name := "the engine first"
		if coreFirst {
			name = "control: the core first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			apply := applyFactsRaw(t, f.pool, f.engine)
			linkDeploy(t, f.pool, apply, f.issue.Key, "", 2, "fix/deploy")
			pr := f.pulls["c"]
			pr.State = record.PullRequestMerged
			seedPR(t, f.pool, pr)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", pr.HeadSHA)
			})
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			request := intake.PullRequestReview{Repo: deployLink.Repo, Number: deployLink.Number, ID: 1, State: "changes_requested",
				CommitID: "head-6990", HeadSHA: "head-6990", Author: "maintainer", AuthorCanWrite: true, Body: "The deploy fails."}
			done := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "pass")
			done.Commit, done.HandoffRecord = pr.HeadSHA, "c-review"
			done.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
			if coreFirst {
				linked := storedPullRequest(t, f.pool, deployLink.Repo, deployLink.Number)
				linked.ReviewDecision = &record.ReviewDecision{State: "changes_requested", Head: "head-6990", Body: "The deploy fails."}
				seedPR(t, f.pool, *linked)
				mustTake(t, "C's reviewer's completion", apply("c-review", done))
				if prompts, roles := mergedWorkTells(t, f); prompts != 0 || roles != 1 {
					t.Fatalf("with the request held before the completion, C's reviewer was told %d times by cap prompt and %d by role message; "+
						"want once, by the core's role message", prompts, roles)
				}
				return
			}
			mustTake(t, "the request for changes on "+linkedPR, apply("linked-rejection", request))
			if prompts, roles := mergedWorkTells(t, f); prompts != 1 || roles != 0 {
				t.Fatalf("after the request, C's reviewer was told %d times by cap prompt and %d by role message; want once, by the engine's cap prompt",
					prompts, roles)
			}
			mustTake(t, "C's reviewer's completion", apply("c-review", done))
			if prompts, roles := mergedWorkTells(t, f); prompts+roles != 1 {
				t.Fatalf("after the request and the completion, C's reviewer was told %d times by cap prompt and %d by role message; want once in all: "+
					"the engine and the core share one told record", prompts, roles)
			}
		})
	}
}

// mergedWorkTells counts the tells to C's reviewer (agent rev-c) that its own work is on main and a
// request for changes decides nothing (requestOnMainTold): the engine's cap prompts, and the workflow
// core's role messages.
func mergedWorkTells(t *testing.T, f *attestationFixture) (prompts, roles int) {
	t.Helper()
	reviewer := agentClaim(t, f.issue.Key, "rev-c")
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Claim == reviewer && requestOnMainTold(message.Body) {
			prompts++
		}
	}
	for _, message := range roleMessagesOf(t, f.pool, f.issue.Key) {
		if message.Role == string(reviewer) && requestOnMainTold(message.Body) {
			roles++
		}
	}
	return prompts, roles
}
