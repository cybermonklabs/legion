package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	planwords "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/jackc/pgx/v5"
)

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
		_, err = seedIssueAt(ctx, tx, rig.records, *issue, at)
		return err
	}); err != nil {
		t.Fatalf("set %s to %s: %v", podUpdateIssue, at, err)
	}
}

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
			contract := rig.claimOf(reviewer).ReviewContract(rig.s.cfg.Projects[rig.s.cfg.Project].CommentReviews)
			if sent := conn.Prompts(); len(sent) != 1 || contract == "" || !strings.Contains(sent[0].Message, task) ||
				!strings.Contains(sent[0].Message, contract) {
				t.Fatalf("the reviewer was sent %+v, want its task once and the review contract %q", sent, contract)
			}
			message := record.RoleMessage{Role: string(token), Body: "Review the current pull request head."}
			row := leasedOutboxRow(t, rig.lane.pool, rig.lane.records, mustOutboxRow(t, podUpdateIssue, message, rig.clock.Now()))
			reviews := rig.s.cfg.Deployment().ReviewsRecordedHead(reviewer, nil)
			held := heldMessage{token: token, role: reviewer, what: "the review message of " + podUpdateIssue,
				message: message.Body, attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered", reviews: reviews}
			if err := rig.lane.deliverHeld(rig.ctx, row, held); err != nil {
				t.Fatalf("deliver the held message in the drifted pod: %v", err)
			}
			if _, delivered := rig.listener.snapshot(); len(delivered) != 1 || delivered[0].topic != rig.roleTopic(reviewer) ||
				delivered[0].message != held.message {
				t.Fatalf("delivered %+v, want the message once, as it stands, to the reviewer's topic", delivered)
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

func madePods(made sandbox.PodContract) podRolesRuntime {
	return podRolesRuntime{podFacts: podFacts{made: made}}
}

func TestCustomReviewPodWaitsAreTargetedToTheReviewCommitsCapability(t *testing.T) {
	t.Parallel()
	commits := roleCommits(planRolesFixture(podUpdateIssue,
		map[claim.Role]planwords.Type{"security-reviewer": planwords.TypeReview, "critic": planwords.TypeReview}, nil))
	for _, role := range []claim.Role{"security-reviewer", "critic", claim.RoleReviewer, claim.RoleTester} {
		pods := newReviewRolePods(madePods(belowReviewCommits("pod-a")), time.Now, quietLogger())
		c := supervise.Claim{Role: role, Issue: podUpdateIssue, State: supervise.StateReady}
		reviews, err := commits.ReviewsRecordedHead(t.Context(), podUpdateIssue, role)
		if err != nil {
			t.Fatalf("read whether the %s reviews a recorded head: %v", role, err)
		}
		want := role == "security-reviewer" || role == "critic"
		if err := pods.waits(c, reviews, "row 1"); (err != nil) != want {
			t.Fatalf("%s waits = %v, want wait=%t above the unchanged general floor", role, err, want)
		}
		pods.pods = madePods(atReviewCommits("pod-b"))
		if err := pods.waits(c, reviews, "row 1"); err != nil {
			t.Fatalf("%s still waits at the review-commits capability: %v", role, err)
		}
	}
}

func TestAPlanReviewRoleWaitsForAPodThatPreparesItsReviewCommits(t *testing.T) {
	t.Parallel()
	const other = "LEGION-999"
	commits := roleCommits(planRolesFixture(podUpdateIssue,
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
	} {
		reviews, err := commits.ReviewsRecordedHead(t.Context(), tc.issue, tc.role)
		if err != nil {
			t.Fatalf("read whether the %s of %s reviews a recorded head: %v", tc.role, tc.issue, err)
		}
		err = pods.waits(supervise.Claim{Role: tc.role, Issue: tc.issue, State: supervise.StateReady}, reviews, "row 1")
		if waits := errors.Is(err, wait.ErrWaiting); waits != tc.waits || (err != nil && !waits) {
			t.Errorf("the %s of %s in a pod below the capability waits = %v, want a wait %t", tc.role, tc.issue, err, tc.waits)
		}
	}
	pods.pods = madePods(atReviewCommits("pod-b"))
	if err := pods.waits(supervise.Claim{Role: "critic", Issue: podUpdateIssue}, true, "row 1"); err != nil {
		t.Errorf("the plan's critic in a pod at the capability = %v, want no wait", err)
	}
}

func TestACustomReviewPodWaitIsLoggedOnceAcrossOtherRolesDecisions(t *testing.T) {
	t.Parallel()
	deployment := planwords.Deployment{Roles: planwords.BuiltinRoles()}
	logs := &testlog.Buffer{}
	pods := newReviewRolePods(madePods(belowReviewCommits("pod-a")), time.Now, slog.New(slog.NewJSONHandler(logs, nil)))
	review := supervise.Claim{Token: mustClaimToken(t, podUpdateIssue, "critic"), Role: "critic", Issue: podUpdateIssue, State: supervise.StateReady}
	if err := pods.waits(review, true, "row 1"); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the custom review role's first decision = %v, want a capability wait", err)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		other := supervise.Claim{Token: mustClaimToken(t, podUpdateIssue, role), Role: role, Issue: review.Issue}
		if err := pods.waits(other, deployment.ReviewsRecordedHead(role, nil), "row 1"); err != nil {
			t.Fatalf("the %s's decision = %v, want no wait", role, err)
		}
		if err := pods.waits(review, true, "row 1"); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the custom review role's decision after %s's = %v, want the same wait", role, err)
		}
	}
	const event = "supervise: the issue pod is replaced before a review role the issue's plan defines starts, because its role-init prepares no recorded review commits for that role"
	if lines := loggedLines(t, logs.String(), event); len(lines) != 1 || lines[0]["pod"] != "pod-a" || lines[0]["issue"] != review.Issue {
		t.Fatalf("wait events = %+v, want one for pod-a of %s", lines, review.Issue)
	}
	pods.pods = madePods(atReviewCommits("pod-b"))
	if err := pods.waits(review, true, "row 1"); err != nil {
		t.Fatalf("the review role after a capable replacement = %v, want no wait", err)
	}
	if _, waiting := pods.waiting[review.Issue]; waiting {
		t.Fatal("the capable replacement left the issue's wait recorded")
	}
	pods.pods = madePods(belowReviewCommits("pod-c"))
	for range 2 {
		if err := pods.waits(review, true, "row 1"); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the review role in the later lacking pod = %v, want a capability wait", err)
		}
	}
	if lines := loggedLines(t, logs.String(), event); len(lines) != 2 || lines[1]["pod"] != "pod-c" || lines[1]["issue"] != review.Issue {
		t.Fatalf("wait events = %+v, want pod-a once and pod-c once", lines)
	}
}

func reviewStepRunner(t *testing.T, role claim.Role, publisher notify.Roles) (*outbox, *supervisor, *store.Pool) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	seedRoleStep(t, pool, records, role, planwords.TypeReview)
	runner, sup := runnerOn(t, pool, records, phase.Step, "in_progress", publisher, quietLogger())
	return runner, sup, pool
}

func TestHeldRoleMessagesWaitForCustomReviewCommitsCapability(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			runner, sup, _ := reviewStepRunner(t, role, publisher)
			sup.deps.RoleCommits = roleCommits(planRolesFixture("LEGION-208", map[claim.Role]planwords.Type{role: planwords.TypeReview}, nil))
			pods := newReviewRolePods(madePods(belowReviewCommits("old-pod")), time.Now, quietLogger())
			sup.deps.DeliveryWaits = pods.waits
			token := mustClaimToken(t, "LEGION-208", role)
			live := liveClaim(1, token, sup.deps.PluginContract)
			live.Token, live.Project, live.Tree, live.Issue, live.Role = token, "legion", "LEGION-208", "LEGION-208", role
			live.State = supervise.StateIdle
			if _, _, err := createPinnedForTest(t, sup, t.Context(), live); err != nil {
				t.Fatal(err)
			}
			message := record.RoleMessage{Role: string(token), Body: "Review the current head sha-2."}
			row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, live.Issue, message, time.Now()))
			reviews := reviewsOf(t, sup, live.Issue, role)
			held := heldMessage{token: token, role: role, what: "the held role message", message: message.Body,
				attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered", reviews: reviews}
			if err := runner.deliverHeld(t.Context(), row, held); !errors.Is(err, wait.ErrWaiting) || !wait.OnlyRoutine(err) {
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
				t.Fatalf("delivered %+v, want the role message once", delivered)
			}
		})
	}
}

func TestAHeldRowEndsItsOwnHoldWhenItEndsUndelivered(t *testing.T) {
	t.Parallel()
	runner, sup, _ := reviewStepRunner(t, "critic", &holderPublisher{})
	pods := newReviewRolePods(madePods(belowReviewCommits("old-pod")), time.Now, quietLogger())
	sup.deps.DeliveryWaits, sup.reviewHolds = pods.waits, pods
	token := mustClaimToken(t, "LEGION-208", "critic")
	failed := liveClaim(1, token, sup.deps.PluginContract)
	failed.Token, failed.Project, failed.Tree, failed.Issue, failed.Role = token, "legion", "LEGION-208", "LEGION-208", "critic"
	failed.State = supervise.StateFailed
	if _, _, err := createPinnedForTest(t, sup, t.Context(), failed); err != nil {
		t.Fatal(err)
	}
	message := record.RoleMessage{Role: string(token), Body: "Review the current head sha-2."}
	row := mustOutboxRow(t, failed.Issue, message, time.Now())
	running := failed
	running.State = supervise.StateIdle
	for _, source := range []string{outboxHoldSource(row.ID), supervise.PendingTaskHold} {
		if err := pods.waits(running, true, source); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the hold of %s = %v, want a capability wait", source, err)
		}
	}
	held := heldMessage{token: token, role: "critic", what: "the held role message", message: message.Body,
		attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered", reviews: true}
	if err := runner.deliverHeld(t.Context(), row, held); err != nil {
		t.Fatalf("the row of a failed claim = %v, want it ended undelivered", err)
	}
	pods.mu.Lock()
	holds := maps.Clone(pods.waiting[failed.Issue].holds)
	pods.mu.Unlock()
	if _, ended := holds[reviewHoldKey{token: token, source: outboxHoldSource(row.ID)}]; ended {
		t.Errorf("the ended row's hold stands: %+v", holds)
	}
	if _, kept := holds[reviewHoldKey{token: token, source: supervise.PendingTaskHold}]; !kept || len(holds) != 1 {
		t.Errorf("the holds after the row ended = %+v, want the pending task's alone", holds)
	}
}

func TestADeliveryWhoseRoleStoppedReviewingEndsItsHold(t *testing.T) {
	t.Parallel()
	pods := newReviewRolePods(madePods(belowReviewCommits("old-pod")), time.Now, quietLogger())
	critic := supervise.Claim{Token: mustClaimToken(t, "LEGION-208", "critic"), Issue: "LEGION-208", Role: "critic"}
	if err := pods.waits(critic, true, supervise.PendingTaskHold); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the review role's task in a pod below the capability = %v, want it held", err)
	}
	if err := pods.waits(critic, false, supervise.PendingTaskHold); err != nil {
		t.Fatalf("the task once its role reviews nothing = %v, want it sent", err)
	}
	if holds := pods.held("LEGION-208", "old-pod"); holds != nil {
		t.Errorf("the holds after the role stopped reviewing = %+v, want none", holds)
	}
}

func TestARowTheWorkflowNoLongerOwesEndsItsOwnHold(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name string
		row  func(critic claim.Token) record.OutboxPayload
	}{
		{name: "a conflict notice", row: func(critic claim.Token) record.OutboxPayload {
			return record.RoleMessage{Role: string(critic), Body: "the pull request conflicts",
				Conflict: &record.ConflictDelivery{Generation: 99, Phase: phase.Step, Repo: "acme/widgets", Number: 86, Head: "sha-2"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			runner, sup, pool := reviewStepRunner(t, "critic", &holderPublisher{})
			pods := newReviewRolePods(madePods(belowReviewCommits("old-pod")), time.Now, quietLogger())
			sup.deps.DeliveryWaits, sup.reviewHolds = pods.waits, pods
			critic := mustClaimToken(t, key, "critic")
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, key, tc.row(critic), time.Now().Add(-time.Minute)))
			id := noticeRowID(t, pool)
			running := supervise.Claim{Token: critic, Issue: key, Role: "critic"}
			for _, source := range []string{outboxHoldSource(id), supervise.PendingTaskHold} {
				if err := pods.waits(running, true, source); !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the hold of %s = %v, want a capability wait", source, err)
				}
			}
			row := claimedRow(t, runner, id)
			err := runner.execute(ctx, row)
			runner.settle(ctx, row, err)
			if err != nil {
				t.Fatalf("the row the workflow no longer owes = %v, want it finished undelivered", err)
			}
			if _, kept := outboxRowOf(t, pool, id); kept {
				t.Fatalf("the row is still queued, want it finished")
			}
			pods.mu.Lock()
			holds := maps.Clone(pods.waiting[key].holds)
			pods.mu.Unlock()
			if _, stands := holds[reviewHoldKey{token: critic, source: outboxHoldSource(id)}]; stands {
				t.Errorf("the finished row's hold stands: %+v", holds)
			}
			if _, kept := holds[reviewHoldKey{token: critic, source: supervise.PendingTaskHold}]; !kept || len(holds) != 1 {
				t.Errorf("the holds after the row finished = %+v, want the pending task's alone", holds)
			}
		})
	}
}
