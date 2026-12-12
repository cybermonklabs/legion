//go:build e2e

// The live proof of a reviewer's first message waiting for its recorded pull request (INFRA-8837
// condition 2, Verification v3 c-reviewer-waits). The rig is first_message_live_test.go's: real
// daemon, listener, Dispatch and OMP. The reviewer's issue has no recorded pull request when the
// message is sent; the daemon creates the claim at once and starts the reviewer's agent once the
// pull request is recorded.
//
// Subtests in-keep and leaves-workflow run here on the full live rig.
//
// Subtests keep-ends and stale-copy (condition 2: the message's keep ends before the PR is
// recorded, or becomes stale) need a controlled listener clock, which the live rig does not
// supply: v3 allows "or a stand-in for it". Their stand-in is the listener suite
// TestAKeptRoleCopyIsForwardedOrReturned in packages/envoy/cmd/listener/role_keep_hour_test.go:
//   - subtest "e" (line ~900): a copy past its hour with no holder receives a dead letter.
//   - subtest "m" (line ~1217): a stale copy (>2 h, no walk claimed it) also receives a dead
//     letter — the fix this PR makes to keptDropStep (role_keep.go:1790-1799).
//   - The control (daemon-go-tddtl): on the pre-fix code, subtest "m" failed because stale
//     copies returned keptCopyEnd and sent no dead letter.
//
// Both subtests run with -race in the integration race farm Job at this head.
package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAReviewerFirstMessageWaitsForItsPullRequest(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	listener := testbuild.EnvoyBinary(t, "./cmd/listener")
	r := startRig(t, rigOptions{
		script: "scripts/e2e/first-message-receipt.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: listener, dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal},
	})
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": r.cfg.Project, "name": "Reviewer wait proof"}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.cfg.Project, "title": "Reviewer wait proof", "labels": []string{"legion"}}, &created)
	if created.Key == "" || !claim.KeyOfProject(r.cfg.Project, created.Key) {
		t.Fatalf("scratch issue %q is not in daemon project %s", created.Key, r.cfg.Project)
	}
	issue := created.Key
	implementer := r.token(issue, claim.RoleImplementer)
	reviewer := r.token(issue, claim.RoleReviewer)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
	seedFirstMessagePlan(t, r, issue, implementer)
	// The GitHub stand-in answers GET /pulls/86 for the PR the in-keep step records, and the
	// repository-role ref read every launch makes.
	const prNumber = 86
	const prHead = "1111111111111111111111111111111111111111"
	github := &liveGitHub{t: t, base: "main", sha: prHead, key: issue, number: prNumber,
		also: map[string]any{}}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP})
	r.githubAPI = github.url

	// No pull request is recorded yet.
	assertNoFirstMessageClaim(t, r, reviewer)
	r.boot()
	r.awaitReady(implementer)
	assertNoFirstMessageClaim(t, r, reviewer)

	// Send the reviewer's first message while no PR exists.
	r.step("in-keep", func() {
		r.front.blockRole(reviewer)
		text := "REVIEWER-FIRST-MESSAGE-" + issue
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer), text, nil, "reviewer-first-"+issue); err != nil {
			t.Fatal(err)
		}
		// The daemon creates the claim but cannot launch the reviewer: no PR.
		r.await("the reviewer's claim created and waiting", 3*time.Minute, func() bool {
			view, found := r.heldClaim(reviewer)
			if !found {
				return false
			}
			return view.State == string(supervise.StateLaunching) &&
				strings.Contains(view.LastStartFailure, "no pull request is recorded")
		})
		// No process should have started.
		if pane := r.rt.current(reviewer); pane != nil {
			t.Fatalf("the reviewer has a process before its PR: pid %d", pane.pid)
		}

		// Record the pull request. The GitHub stand-in already answers GET /pulls/86.
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: liveRepo, Number: prNumber, Branch: "legion/" + issue,
				HeadSHA: prHead, State: record.PullRequestOpen, Failing: []string{}})
		}); err != nil {
			t.Fatal(err)
		}
		r.front.unblockRole(reviewer)
		firstMessageAwaitInput(t, r, reviewer, text)
		waitFirstMessageStartSettled(t, r, issue, reviewer)
		assertOneFirstMessageProcess(t, r, reviewer)
	})

	r.step("leaves-workflow", func() {
		// Create a second issue whose reviewer's message is sent before any PR, then close it.
		var second struct {
			Key string `json:"key"`
		}
		dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": r.cfg.Project, "title": "Reviewer wait leaves-workflow", "labels": []string{"legion"}}, &second)
		if second.Key == "" {
			t.Fatal("no second issue created")
		}
		issue2 := second.Key
		implementer2 := r.token(issue2, claim.RoleImplementer)
		reviewer2 := r.token(issue2, claim.RoleReviewer)

		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := r.records.PutIssue(ctx, tx, record.Issue{
				Key: issue2, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: issue2,
				Project: r.cfg.Project, Title: "Reviewer wait leaves-workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true,
			}); err != nil {
				return err
			}
			return r.admit(context.Background(), tx, issue2)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.st.OpenTreeLifecycle(context.Background(), r.project, issue2, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", issue2, err)
		}
		seedFirstMessagePlan(t, r, issue2, implementer2)
		if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
			Token: implementer2, Project: r.project, Tree: issue2, Issue: issue2, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-leaves"),
			ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("admit implementer2: %v", err)
		}

		text2 := "REVIEWER-LEAVES-" + issue2
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer2), text2, nil, "reviewer-leaves-"+issue2); err != nil {
			t.Fatal(err)
		}
		r.await("the second reviewer's claim waiting", 3*time.Minute, func() bool {
			view, found := r.heldClaim(reviewer2)
			return found && view.State == string(supervise.StateLaunching) &&
				strings.Contains(view.LastStartFailure, "no pull request is recorded")
		})
		// Close the issue: the daemon suspends the claim.
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutIssue(ctx, tx, record.Issue{
				Key: issue2, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: issue2,
				Project: r.cfg.Project, Title: "Reviewer wait leaves-workflow", Phase: phase.Done, Generation: 2, Status: "done",
				DispatchStatus: "done", Rank: "V", LastDispatchSeq: 2, HandedOver: true,
			})
		}); err != nil {
			t.Fatal(err)
		}
		// Wait for the claim to leave launching.
		r.await("the second reviewer's claim suspended or retired", time.Minute, func() bool {
			view, found := r.heldClaim(reviewer2)
			if !found {
				return true
			}
			return view.State != string(supervise.StateLaunching)
		})
		if pane := r.rt.current(reviewer2); pane != nil {
			t.Fatalf("the closed issue's reviewer has a process: pid %d", pane.pid)
		}
	})
}
