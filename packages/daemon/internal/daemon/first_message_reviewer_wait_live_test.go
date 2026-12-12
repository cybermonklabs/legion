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
)

func TestAReviewerFirstMessageWaitsForItsPullRequest(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	listener := testbuild.EnvoyBinary(t, "./cmd/listener")
	r := startRig(t, rigOptions{
		script: "scripts/e2e/first-message-reviewer-wait.sh", model: rigModelStandin, dispatch: true,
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
	// A second issue, whose reviewer waits for a pull request until the issue leaves the
	// workflow (subtest leaves-workflow). Both are seeded before the boot, so the stand-in
	// Dispatch the daemon reads holds both (rig_live_test.go, rigOptions.dispatch).
	var second struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.cfg.Project, "title": "Reviewer wait leaves-workflow", "labels": []string{"legion"}}, &second)
	if second.Key == "" || !claim.KeyOfProject(r.cfg.Project, second.Key) {
		t.Fatalf("scratch issue %q is not in daemon project %s", second.Key, r.cfg.Project)
	}
	issue2 := second.Key
	implementer := r.token(issue, claim.RoleImplementer)
	reviewer := r.token(issue, claim.RoleReviewer)
	implementer2 := r.token(issue2, claim.RoleImplementer)
	reviewer2 := r.token(issue2, claim.RoleReviewer)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."},
		rigSeed{issue: issue2, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
	seedFirstMessagePlan(t, r, issue, implementer)
	seedFirstMessagePlan(t, r, issue2, implementer2)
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
	assertNoFirstMessageClaim(t, r, reviewer2)
	r.boot()
	r.awaitReady(implementer)
	r.awaitReady(implementer2)
	assertNoFirstMessageClaim(t, r, reviewer)
	assertNoFirstMessageClaim(t, r, reviewer2)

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
		// The second issue's reviewer is sent its first message while no pull request exists,
		// then the issue leaves the workflow before one is recorded.
		text2 := "REVIEWER-LEAVES-" + issue2
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer2), text2, nil, "reviewer-leaves-"+issue2); err != nil {
			t.Fatal(err)
		}
		r.await("the second reviewer's claim waiting", 3*time.Minute, func() bool {
			view, found := r.heldClaim(reviewer2)
			return found && view.State == string(supervise.StateLaunching) &&
				strings.Contains(view.LastStartFailure, "no pull request is recorded")
		})
		// A person moves the issue to backlog: the stand-in Dispatch the daemon reads moves, and
		// Dispatch's own issue.updated event reaches the daemon's intake, as the other live
		// proofs drive a status change (admission_issues_live_test.go, publishStatus).
		r.board.place(issue2, "backlog", "", true)
		r.publishDispatch("notifications.dispatch.issue."+issue2+".issue.updated", map[string]any{
			"issue_key": issue2, "project": r.cfg.Project, "seq": 2, "type": "issue.updated",
			"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true,
			"created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"payload": map[string]any{
				"key": issue2, "status": "backlog", "title": "the rig's issue " + issue2, "parent": "", "rank": "U",
				"labels": liveDispatchLabels(true), "last_seq": 2, "project": r.cfg.Project, "resolved_repo": liveRepo,
			},
		})
		r.await("the second reviewer's claim suspended or retired", 2*time.Minute, func() bool {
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
