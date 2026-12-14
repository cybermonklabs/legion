package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// setPodUpdatePhase changes the real workflow record the rig's phase predicate reads.
func setPodUpdatePhase(t *testing.T, rig *podUpdateRig, at phase.Phase) {
	t.Helper()
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := rig.records.Issue(ctx, tx, podUpdateIssue)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("read the issue %s: no record", podUpdateIssue)
		}
		issue.Phase = at
		return rig.records.PutIssue(ctx, tx, *issue)
	}); err != nil {
		t.Fatalf("set %s to %s: %v", podUpdateIssue, at, err)
	}
}

// A reviewer receives its task and held message while replacement of a drifted pod is paced.
// Neither floor drift nor an image mismatch adds a reviewer-only delivery hold or bypasses the
// project's opening limits.
func TestAReviewerReceivesItsTaskAndMessageWhilePodReplacementIsPaced(t *testing.T) {
	t.Parallel()
	for _, kind := range []runtime.DriftKind{runtime.DriftImage, runtime.DriftFloor} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			reviewer := claim.RoleReviewer
			rig := newPodUpdateRig(t, readyWorker(reviewer))
			setPodUpdatePhase(t, rig, phase.Reviewing)
			rig.s.cfg.PodUpdateMaxOpenRounds, rig.s.cfg.PodUpdateRoundsPerMinute = new(0), new(0)
			rig.driftsBy(driftOf(kind))
			token := rig.tokens[reviewer]
			const task = "Review the pull request at its head."
			rig.handle(reviewer, supervise.RequestDeliver{Claim: token, Task: task, Phase: phase.Reviewing, Generation: 1})
			rig.settle(reviewer)
			conn := rig.workers[reviewer]
			testwait.Eventually(t, "the reviewer's task in the drifted pod", func() bool { return len(conn.Prompts()) > 0 })
			if sent := conn.Prompts(); len(sent) != 1 || !strings.Contains(sent[0].Message, task) {
				t.Fatalf("the reviewer was sent %+v, want its task once", sent)
			}
			hold := record.MergeForwardMessage{Role: reviewer, Step: record.MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing,
				PullRequest: 42, Why: record.ConflictCheckNotGreen}
			row := mustOutboxRow(t, podUpdateIssue, hold, rig.clock.Now())
			reviews := rig.s.cfg.Deployment().ReviewsRecordedHead(hold.Role, nil)
			held := heldMessage{issue: record.Issue{Key: podUpdateIssue, Tree: podUpdateIssue, Repo: podUpdateRepo, Phase: phase.Reviewing},
				phase: hold.Phase, token: token, role: reviewer, what: "the merge-forward hold of " + podUpdateIssue,
				message: hold.MessageOf(podUpdateIssue, record.PullRequest{Repo: podUpdateRepo}, reviews), attributes: []any{"row", row.ID},
				claimEnded: "ended", delivered: "delivered", reviews: reviews}
			if err := rig.lane.deliverHeld(rig.ctx, row, held); err != nil {
				t.Fatalf("deliver the held message in the drifted pod: %v", err)
			}
			if _, delivered := rig.listener.snapshot(); len(delivered) != 1 || delivered[0].message != held.message || delivered[0].topic != rig.roleTopic(reviewer) {
				t.Fatalf("delivered %+v, want the hold once to the reviewer's topic", delivered)
			}
			rig.tick()
			rig.awaitPosted(reviewer)
			if c := rig.claimOf(reviewer); c.UpdateRound != "" || podOf(c.Locator) != podUpdatePod {
				t.Fatalf("the reviewer records round %q in pod %s, want no round and the original pod %s", c.UpdateRound, podOf(c.Locator), podUpdatePod)
			}
			if replaced, byIssue := rig.replacements(), rig.issueReplacements(); len(replaced) != 0 || len(byIssue) != 0 {
				t.Fatalf("the pod was replaced %+v through a process and %+v by issue, want neither", replaced, byIssue)
			}
		})
	}
}

// madePods is the runtime whose issue pods' role-init records its maker as made says, read by the
// rule the Sandbox runtime reads (podRolesRuntime.PodLacksReviewCommits).
func madePods(made sandbox.PodContract) podRolesRuntime {
	return podRolesRuntime{podFacts: podFacts{made: made}}
}

// A review role the deployment defines waits for a pod whose role-init prepares its recorded
// review commits (the joined-step-reports contract entry), above an unchanged general floor; the
// built-in reviewer and every other role wait on nothing, and no role waits once the pod records
// the capability.
func TestCustomReviewPodWaitsAreTargetedToTheReviewCommitsCapability(t *testing.T) {
	t.Parallel()
	deployment := planwords.Deployment{Roles: planwords.BuiltinRoles()}
	for _, role := range []string{"security-reviewer", "critic"} {
		deployment.Roles[role] = planwords.RoleDef{Name: role, Type: planwords.TypeReview}
	}
	for _, role := range []claim.Role{"security-reviewer", "critic", claim.RoleReviewer, claim.RoleTester} {
		pods := newReviewRolePods(madePods(belowReviewCommits("pod-a")), time.Now, quietLogger())
		c := supervise.Claim{Role: role, Issue: podUpdateIssue, State: supervise.StateReady}
		reviews := deployment.ReviewsRecordedHead(role, nil)
		want := role == "security-reviewer" || role == "critic"
		if err := pods.waits(c, reviews); (err != nil) != want {
			t.Fatalf("%s waits = %v, want wait=%t above the unchanged general floor", role, err, want)
		}
		pods.pods = madePods(atReviewCommits("pod-b"))
		if err := pods.waits(c, reviews); err != nil {
			t.Fatalf("%s still waits at the review-commits capability: %v", role, err)
		}
	}
}

// A role of type review an issue's plan defines waits for a pod whose role-init prepares its
// recorded review commits, as a review role of the deployment does, on that issue alone: the same
// name on an issue whose plan defines none waits on nothing, and the plan's role of type testing
// over the deployment's review role of its name waits on nothing, while that deployment's role on an
// issue whose plan defines none still waits. Each claim's answer is the daemon's reader's for its
// issue (roleCommits), which the caller reads and hands the wait, so the wait reads no role's
// definition itself; a review role in a pod at the capability waits on nothing.
func TestAPlanReviewRoleWaitsForAPodThatPreparesItsReviewCommits(t *testing.T) {
	t.Parallel()
	const other = "LEGION-999"
	commits := roleCommits(planRolesFixture(podUpdateIssue, map[claim.Role]planwords.Type{"prober": planwords.TypeReview},
		map[claim.Role]planwords.Type{"critic": planwords.TypeReview, "prober": planwords.TypeTesting}, nil))
	pods := newReviewRolePods(madePods(belowReviewCommits("pod-a")), time.Now, quietLogger())
	for _, tc := range []struct {
		role  claim.Role
		issue string
		waits bool
	}{
		{"critic", podUpdateIssue, true},
		{"critic", other, false},
		{"prober", podUpdateIssue, false},
		{"prober", other, true},
	} {
		reviews, err := commits.ReviewsRecordedHead(t.Context(), tc.issue, tc.role)
		if err != nil {
			t.Fatalf("read whether the %s of %s reviews a recorded head: %v", tc.role, tc.issue, err)
		}
		err = pods.waits(supervise.Claim{Role: tc.role, Issue: tc.issue, State: supervise.StateReady}, reviews)
		if waits := errors.Is(err, wait.ErrWaiting); waits != tc.waits || (err != nil && !waits) {
			t.Errorf("the %s of %s in a pod below the capability waits = %v, want a wait %t", tc.role, tc.issue, err, tc.waits)
		}
	}
	pods.pods = madePods(atReviewCommits("pod-b"))
	if err := pods.waits(supervise.Claim{Role: "critic", Issue: podUpdateIssue}, true); err != nil {
		t.Errorf("the plan's critic in a pod at the capability = %v, want no wait", err)
	}
}

// Decisions for another role must not erase an issue's recorded review-role wait.
func TestACustomReviewPodWaitIsLoggedOnceAcrossOtherRolesDecisions(t *testing.T) {
	t.Parallel()
	deployment := planwords.Deployment{Roles: planwords.BuiltinRoles()}
	deployment.Roles["critic"] = planwords.RoleDef{Name: "critic", Type: planwords.TypeReview}
	logs := &testlog.Buffer{}
	pods := newReviewRolePods(madePods(belowReviewCommits("pod-a")), time.Now, slog.New(slog.NewJSONHandler(logs, nil)))
	review := supervise.Claim{Role: "critic", Issue: podUpdateIssue, State: supervise.StateReady}
	if err := pods.waits(review, true); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the custom review role's first decision = %v, want a capability wait", err)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		if err := pods.waits(supervise.Claim{Role: role, Issue: review.Issue}, deployment.ReviewsRecordedHead(role, nil)); err != nil {
			t.Fatalf("the %s's decision = %v, want no wait", role, err)
		}
		if err := pods.waits(review, true); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the custom review role's decision after %s's = %v, want the same wait", role, err)
		}
	}
	const event = "supervise: the issue pod is replaced before a review role the deployment or the issue's plan defines starts, because its role-init prepares no recorded review commits for that role"
	if lines := loggedLines(t, logs.String(), event); len(lines) != 1 || lines[0]["pod"] != "pod-a" || lines[0]["issue"] != review.Issue {
		t.Fatalf("wait events = %+v, want one for pod-a of %s", lines, review.Issue)
	}
	pods.pods = madePods(atReviewCommits("pod-b"))
	if err := pods.waits(review, true); err != nil {
		t.Fatalf("the review role after a capable replacement = %v, want no wait", err)
	}
	if _, waiting := pods.waiting[review.Issue]; waiting {
		t.Fatal("the capable replacement left the issue's wait recorded")
	}
	pods.pods = madePods(belowReviewCommits("pod-c"))
	for range 2 {
		if err := pods.waits(review, true); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the review role in the later lacking pod = %v, want a capability wait", err)
		}
	}
	if lines := loggedLines(t, logs.String(), event); len(lines) != 2 || lines[1]["pod"] != "pod-c" || lines[1]["issue"] != review.Issue {
		t.Fatalf("wait events = %+v, want pod-a once and pod-c once", lines)
	}
}

// A message the daemon holds for a review role the deployment defines, here a merge forward's
// landed message, waits, published nowhere, while the role's pod lacks the role-init that prepares
// its recorded review commits, and is published once, to the role at its recorded head, once the
// pod that replaces it records the capability.
func TestHeldLandedMessagesWaitForCustomReviewCommitsCapability(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			runner, sup, _ := runnerIn(t, phase.Step, "in_progress", publisher, quietLogger())
			deployment := planwords.Deployment{Roles: planwords.BuiltinRoles()}
			deployment.Roles[string(role)] = planwords.RoleDef{Name: string(role), Type: planwords.TypeReview}
			sup.deps.RoleCommits = deployment.CommitsOf(nil)
			pods := newReviewRolePods(madePods(belowReviewCommits("old-pod")), time.Now, quietLogger())
			sup.deps.DeliveryWaits = pods.waits
			sup.deps.ReviewHead = (&pullRequestHead{head: "sha-2"}).read
			token := mustClaimToken(t, "LEGION-208", role)
			live := liveClaim(1, token, sup.deps.PluginContract)
			live.Token, live.Project, live.Tree, live.Issue, live.Role = token, "legion", "LEGION-208", "LEGION-208", role
			live.State, live.ReviewLaunchHead, live.ReviewLaunchGeneration = supervise.StateIdle, "sha-2", live.Generation
			if _, _, err := sup.Create(t.Context(), live, ""); err != nil {
				t.Fatal(err)
			}
			landed := record.MergeForwardMessage{Role: role, Step: record.MergeForwardLanded, Head: "sha-1", Landed: "sha-2",
				Base: "main", Phase: phase.Step, PullRequest: 86}
			row := mustOutboxRow(t, live.Issue, landed, time.Now())
			reviews := reviewsOf(t, sup, live.Issue, role)
			held := heldMessage{issue: record.Issue{Key: live.Issue, Tree: live.Tree, Repo: "acme/widgets", Phase: phase.Step},
				token: token, role: role, what: "the held landed message", message: landed.MessageOf(live.Issue, record.PullRequest{Repo: "acme/widgets"}, reviews),
				attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered", reviews: reviews}
			if err := runner.deliverHeld(t.Context(), row, held); !errors.Is(err, wait.ErrWaiting) || !routineWait(err) {
				t.Fatalf("%s's message in an old pod = %v, want a routine capability wait", role, err)
			}
			if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
				t.Fatalf("published %d times (%+v) into an incompatible pod, want none", attempts, delivered)
			}
			pods.pods = madePods(atReviewCommits("new-pod"))
			if err := runner.deliverHeld(t.Context(), row, held); err != nil {
				t.Fatalf("%s's message after replacement = %v", role, err)
			}
			if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].message != held.message {
				t.Fatalf("delivered %+v, want the landed message once", delivered)
			}
		})
	}
}

// A conflict notice addressed to a numbered agent of a review role, critic-2, is judged by its
// claim's role, critic, as the claim's machine and the pod-update sweep judge it: the role reviews
// a recorded head, so the delivery waits for a pod whose role-init prepares its recorded review
// commits. A row to a slot named for its role, of which this daemon supervises no claim, is judged
// by that name.
//
// The fault it guards: the notice judged its recipient by the slot's name, critic-2, which names
// no role, so it reviewed nothing and was published into the old pod at any head.
func TestAConflictNoticeJudgesANumberedAgentByItsClaimsRole(t *testing.T) {
	t.Parallel()
	runner, sup, _ := runnerIn(t, phase.Step, "in_progress", &holderPublisher{}, quietLogger())
	deployment := planwords.Deployment{Roles: planwords.BuiltinRoles()}
	deployment.Roles["critic"] = planwords.RoleDef{Name: "critic", Type: planwords.TypeReview}
	sup.deps.RoleCommits = deployment.CommitsOf(nil)
	numbered := mustClaimToken(t, "LEGION-208", "critic-2")
	live := liveClaim(1, numbered, sup.deps.PluginContract)
	live.Token, live.Project, live.Tree, live.Issue, live.Role = numbered, "legion", "LEGION-208", "LEGION-208", "critic"
	live.State = supervise.StateIdle
	if _, _, err := sup.Create(t.Context(), live, ""); err != nil {
		t.Fatal(err)
	}
	pods := newReviewRolePods(madePods(belowReviewCommits("old-pod")), time.Now, quietLogger())
	for _, token := range []claim.Token{numbered, mustClaimToken(t, "LEGION-208", "critic")} {
		role := runner.recipientRole(token)
		reviews := reviewsOf(t, sup, "LEGION-208", role)
		if role != "critic" || !reviews {
			t.Fatalf("the notice to %s judged its role %q, reviews=%t; want critic, a review role", token, role, reviews)
		}
		if err := pods.waits(supervise.Claim{Token: token, Issue: "LEGION-208", Role: role}, reviews); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the notice to %s in a pod below the capability = %v, want it held", token, err)
		}
	}
}
