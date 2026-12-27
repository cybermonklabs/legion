//go:build e2e

package daemon

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAReviewerFirstMessageWaitsForItsPullRequest(t *testing.T) {
	standIn := newDoneByChecksGitHub(t)
	r := startFirstMessageRig(t, "scripts/e2e/first-message-reviewer-wait.sh", "Reviewer wait proof", func(opts *rigOptions) {
		opts.dispatchGitHub = standIn.url
	})
	issue := firstMessageIssue(t, r, "Reviewer wait proof", true)
	issue2 := firstMessageIssue(t, r, "Reviewer wait leaves-workflow", true)
	reviewer, reviewer2 := r.token(issue, claim.RoleReviewer), r.token(issue2, claim.RoleReviewer)
	client := firstMessageTaskClient(t, r, r.scratch.base)
	seedFirstMessageTasks(t, r, client, issue, firstMessageLiveRepository, true)
	seedFirstMessageTasks(t, r, client, issue2, firstMessageLiveRepository, false)
	serveFirstMessageGitHub(t, r, issue, firstMessageLiveRepository)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, nil)
	assertNoFirstMessageClaim(t, r, reviewer)
	assertNoFirstMessageClaim(t, r, reviewer2)
	r.boot()
	r.awaitReady(r.token(issue, claim.RoleImplementer))
	r.awaitReady(r.token(issue2, claim.RoleImplementer))

	text := "REVIEWER-FIRST-MESSAGE-" + issue
	r.step("event", func() {
		wake := firstMessageLastWake(r, reviewer, true)
		for range 2 {
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer), text, nil, "reviewer-first-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
		}
		firstMessageAwaitWakeAck(t, r, reviewer, true, wake)
		firstMessageAssertNoTaskLaunch(t, r, client, issue, reviewer)
		firstMessageMakeChecksReady(t, r, client, issue, firstMessageLiveRepository.head)
		firstMessageTaskAttempt(t, r, client, issue, claim.RoleTester)
		wake = firstMessageLastWake(r, reviewer, true)
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer), text, nil, "reviewer-first-"+issue, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
		firstMessageAwaitWakeAck(t, r, reviewer, true, wake)
		firstMessageAssertNoTaskLaunch(t, r, client, issue, reviewer)
	})

	r.step("in-keep", func() {
		standIn.open(firstMessagePullRequest, claim.IssueBranch(issue), firstMessageLiveRepository.head)
		standIn.setPullProse(firstMessagePullRequest, issue, "Dispatch: "+issue)
		r.publishPullRequest(livePullRequestEvent{action: "opened", number: firstMessagePullRequest,
			issue: issue, head: firstMessageLiveRepository.head, base: firstMessageLiveRepository.branch, title: issue, updated: time.Now().UTC()}, "reviewer-pull-"+issue)
		r.await("Dispatch to name the assigned review pull request", 3*time.Minute, func() bool {
			snapshot, err := client.WorkflowSnapshot(testwait.Context(t), issue)
			if err != nil {
				t.Fatalf("read the review pull request in Dispatch: %v", err)
			}
			return slices.ContainsFunc(snapshot.PullRequests, func(p dispatch.WorkflowPull) bool {
				return p.Number == firstMessagePullRequest && p.Repository == firstMessageLiveRepository.name && p.Head == firstMessageLiveRepository.head
			})
		})
		_, launch := firstMessageTaskAttempt(t, r, client, issue, claim.RoleReviewer)
		if launch.Placement == nil || launch.Placement.PullRequest != firstMessagePullRequest || launch.Placement.Revision != firstMessageLiveRepository.head {
			t.Fatalf("review launched without its exact assigned pull request and head: %+v", launch.Placement)
		}
		firstMessageAwaitKeptTaskInput(t, r, reviewer, text)
	})

	r.step("leaves-workflow", func() {
		text2 := "REVIEWER-LEAVES-" + issue2
		wake := firstMessageLastWake(r, reviewer2, true)
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer2), text2, nil, "reviewer-leaves-"+issue2, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
		firstMessageAwaitWakeAck(t, r, reviewer2, true, wake)
		firstMessageAssertNoTaskLaunch(t, r, client, issue2, reviewer2)
		dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue2, map[string]string{"status": "backlog"}, nil)
		wake = firstMessageLastWake(r, reviewer2, true)
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer2), text2, nil, "reviewer-backlog-"+issue2, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
		firstMessageAwaitWakeAck(t, r, reviewer2, true, wake)
		firstMessageAssertNoTaskLaunch(t, r, client, issue2, reviewer2)
	})
}

func firstMessageAssertNoTaskLaunch(t *testing.T, r *rig, client *dispatch.HTTPClient, issue string, worker claim.Token) {
	t.Helper()
	assertNoFirstMessageClaim(t, r, worker)
	for _, pane := range r.rt.startedPanes() {
		if pane.spec.Claim == worker {
			t.Fatalf("the reviewer of %s started pid %d before work was ready, want none", issue, pane.pid)
		}
	}
	snapshot, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil {
		t.Fatalf("read %s's workflow before the review can launch: %v", issue, err)
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.Definition.Role == string(claim.RoleReviewer) && len(attempt.Launches) != 0 {
			t.Fatalf("Dispatch confirmed review of %s before its work was ready: %+v", issue, attempt.Launches)
		}
	}
}
