package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// scriptedPodContracts is the Sandbox runtime's reading of the contract an issue's live pod
// records ((*sandbox.Runtime).IssuePodContract), as a test scripts it: pod, live, for every issue.
func scriptedPodContracts(pod sandbox.PodContract, live bool) func(string) (sandbox.PodContract, bool) {
	return func(string) (sandbox.PodContract, bool) { return pod, live }
}

// beforeReviewerClone is the contract a pod a daemon just before the reviewer's own clone made
// records: one below the number this build gives that entry (api.NumberedEntries, slug
// reviewer-own-clone), which is the floor this release ships (version.go's DaemonAPIFloor).
func beforeReviewerClone(t *testing.T) sandbox.PodContract {
	t.Helper()
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == "reviewer-own-clone" {
			return sandbox.PodContract{Pod: podUpdatePod, Recorded: strconv.Itoa(entry.Number - 1), Present: true}
		}
	}
	t.Fatal("this build holds no contract entry reviewer-own-clone")
	return sandbox.PodContract{}
}

// A reviewer starts only in an issue pod at or above the contract floor this release ships, which
// is the entry of the reviewer's own clone: a pod made just before that entry runs a role-init that
// makes no such clone. Here the reviewer's pod records that contract, and the floor rule the
// daemon ships (sandboxContracts) reads it below the floor: the Sandbox runtime refuses the
// reviewer's relaunch for want of the pod's round (runtime.AwaitingPodRound, which the runtime
// answers by that same rule), the floor's drift breaks the pod, and the project's two limits on
// openings hold every round back (none may be open, none opened this minute). The sweep opens the
// pod's round at once all the same, since a reviewer waits on it, writes the one line that says so
// with the issue, the pod, the contract it records and the floor, replaces the pod through the
// refused claim, and the reviewer's next try starts in the pod that replaced it.
//
// An implementer that waits on the same pod under the same limits is held back by them: only a
// reviewer's wait opens a round outside the pacing.
func TestAReviewerStartInAPodBelowTheFloorReplacesThePodFirst(t *testing.T) {
	t.Parallel()
	contracts := sandboxContracts()
	made := beforeReviewerClone(t)
	reason, below := contracts.Below(made)
	for _, tc := range []struct {
		role    claim.Role
		unpaced bool
	}{{claim.RoleReviewer, true}, {claim.RoleImplementer, false}} {
		t.Run(string(tc.role), func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(tc.role))
			token := rig.tokens[tc.role]
			rig.s.reviewerPods = newReviewerPods(rig.rt, contracts, nil, rig.log)
			rig.s.reviewerPods.pods = scriptedPodContracts(made, true)
			rig.s.cfg.PodUpdateMaxOpenRounds, rig.s.cfg.PodUpdateRoundsPerMinute = new(0), new(0)
			if below {
				rig.driftsBy(reason)
			}
			refuse := func(method string) func(context.Context) error {
				return func(context.Context) error {
					if len(rig.rt.CallsOf("ReplacePod")) > 0 || !below {
						return nil
					}
					launches := rig.rt.CallsOf(method)
					return awaitingRound(token, podUpdatePod, launches[len(launches)-1].Spec.Generation)
				}
			}
			rig.rt.OnResume, rig.rt.OnSpawn = refuse("Resume"), refuse("Spawn")

			m, _ := rig.sup.Machine(token)
			ended := rig.claimOf(tc.role).Locator
			err := m.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *ended, Kind: runtime.Gone, At: rig.clock.Now()}})
			if !errors.Is(err, runtime.ErrAwaitingPodRound) {
				t.Fatalf("the %s's relaunch into a pod recorded at %s under the floor %d answered %v, want the runtime's wait for its pod's round",
					tc.role, made.Recorded, contracts.Floor, err)
			}
			refused := rig.rt.CallsOf("Resume")
			generation := refused[len(refused)-1].Spec.Generation

			rig.tick()
			lines := loggedLines(t, rig.logs.String(), reviewerPodReplacedLine)
			if !tc.unpaced {
				if c := rig.claimOf(tc.role); c.UpdateRound != "" {
					t.Fatalf("the %s's pod opened round %q under limits that hold every opening back, want none", tc.role, c.UpdateRound)
				}
				if len(lines) != 0 {
					t.Fatalf("the sweep wrote %+v for the %s, want no reviewer's line", lines, tc.role)
				}
				return
			}
			rig.awaitRound(tc.role, podUpdateRound)
			if len(lines) != 1 {
				t.Fatalf("the sweep wrote %+v, want one line %q", lines, reviewerPodReplacedLine)
			}
			for field, want := range map[string]any{"issue": podUpdateIssue, "pod": podUpdatePod, "contract": made.Recorded, "floor": float64(contracts.Floor)} {
				if lines[0][field] != want {
					t.Errorf("the line's %s = %v, want %v", field, lines[0][field], want)
				}
			}
			replaced := rig.awaitReplacement(1, "through the reviewer whose start waits on it")
			if got := replaced[0].Pod; got.Claim != token || got.Locator == nil ||
				!reflect.DeepEqual(*got.Locator, awaitedLocator(token, podUpdatePod, generation)) {
				t.Fatalf("ReplacePod was asked %+v, want the refused reviewer's own locator in pod %s", got, podUpdatePod)
			}
			rig.awaitClaim(tc.role, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })

			rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)})
			rig.workers[tc.role] = fake.NewConn()
			rig.conns.Register(token, rig.workers[tc.role])
			rig.retryLaunch()
			if c := rig.claimOf(tc.role); podOf(c.Locator) != podUpdateReplacementPod || c.AwaitsPod != nil {
				t.Fatalf("the reviewer's try after the round is at %+v waiting on %+v, want it in the pod %s", c.Locator, c.AwaitsPod, podUpdateReplacementPod)
			}
			rig.tick()
			if again := loggedLines(t, rig.logs.String(), reviewerPodReplacedLine); len(again) != 1 {
				t.Errorf("the line was written %d times, want once for the pod", len(again))
			}
		})
	}
}

// A reviewer's process already running in an issue pod below the contract floor is handed nothing
// there: its task and a held message wait, routinely, naming the pod and the floor
// (reviewerPods.waits), the pod is recorded as the one the issue's reviewer waits on (waitsFor),
// and the stale-plugin lane leaves the reviewer to the pod's round (behind, staleForTheLane). A
// tester in the same pod, a reviewer in a pod at the floor, and a reviewer whose pod the runtime
// does not answer live are held by none of it.
func TestAReviewerInAPodBelowTheFloorIsHandedNothingThere(t *testing.T) {
	t.Parallel()
	contracts := sandbox.Contracts{Daemon: 300, Floor: 296, FirstFloor: 293}
	below := sandbox.PodContract{Pod: "pod-a", Recorded: "295", Present: true}
	reviewer := supervise.Claim{Token: "legion-legion-legion-484-reviewer", Role: claim.RoleReviewer, Issue: podUpdateIssue,
		Session: "s", State: supervise.StateReady, PluginContract: 1}
	tester := reviewer
	tester.Token, tester.Role = "legion-legion-legion-484-tester", claim.RoleTester
	for _, tc := range []struct {
		name    string
		pod     sandbox.PodContract
		live    bool
		c       supervise.Claim
		holding bool
	}{
		{"a reviewer in a pod below the floor", below, true, reviewer, true},
		{"a tester in that pod", below, true, tester, false},
		{"a reviewer in a pod at the floor", sandbox.PodContract{Pod: "pod-a", Recorded: "296", Present: true}, true, reviewer, false},
		{"a reviewer whose pod is not live", below, false, reviewer, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pods := newReviewerPods(nil, contracts, nil, quietLogger())
			pods.pods = scriptedPodContracts(tc.pod, tc.live)
			err := pods.waits(tc.c)
			if (err != nil) != tc.holding || pods.behind(tc.c) != tc.holding || pods.waitsFor(podUpdateIssue, "pod-a") != tc.holding {
				t.Fatalf("waits = %v, behind %v, waitsFor %v; want each holding: %v", err, pods.behind(tc.c), pods.waitsFor(podUpdateIssue, "pod-a"), tc.holding)
			}
			if taken := staleForTheLane(tc.c, nil, pods.behind); taken == tc.holding {
				t.Fatalf("the stale-plugin lane takes the claim: %v, want %v", taken, !tc.holding)
			}
			if !tc.holding {
				return
			}
			if !routineWait(err) || !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the hold %v is not a routine wait", err)
			}
			if want := fmt.Sprintf("the reviewer of %s starts only in a pod at or above the contract floor 296, and its pod pod-a was made at contract 295, below the floor 296", podUpdateIssue); !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("the hold says %q, want it to begin %q", err, want)
			}
		})
	}
}

// A ready reviewer whose process runs in an issue pod below the contract floor, with a task
// pending on its claim and a merge forward's hold that the daemon holds for it, under limits of 0
// that hold every other round back: the machine sends it no task there (supervise.Deps.DeliveryWaits),
// the held message is not published there (deliverHeld), and the sweep opens the pod's round all
// the same, outside the limits, since a reviewer waits on it (reviewerWaitsOnFloor's waitsFor).
// The reviewer answers the round, the round replaces the pod, and the reviewer's process in the
// pod that replaced it, which records this daemon's contract, gets the task and then the message.
func TestAReviewerBelowTheFloorIsToldItsTaskAndItsHeldMessageOnlyInThePodThatReplacesIt(t *testing.T) {
	t.Parallel()
	contracts := sandboxContracts()
	below := beforeReviewerClone(t)
	reason, isBelow := contracts.Below(below)
	if !isBelow {
		t.Fatalf("a pod recorded at %s is not below the floor %d, so this test holds nothing", below.Recorded, contracts.Floor)
	}
	reviewer := claim.RoleReviewer
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{reviewerPods: func(rt *fake.Runtime) func(string) (sandbox.PodContract, bool) {
		return func(string) (sandbox.PodContract, bool) {
			if len(rt.CallsOf("ReplacePod")) == 0 {
				return below, true
			}
			return sandbox.PodContract{Pod: podUpdateReplacementPod, Recorded: strconv.Itoa(contracts.Daemon), Present: true}, true
		}
	}}, readyWorker(reviewer))
	token := rig.tokens[reviewer]
	rig.s.cfg.PodUpdateMaxOpenRounds, rig.s.cfg.PodUpdateRoundsPerMinute = new(0), new(0)
	rig.driftsBy(reason)
	old := rig.workers[reviewer]
	// The reviewer's process ends with its pod, as the Sandbox runtime's ReplacePod returns only
	// once the pod is gone: its shim's connection goes with it.
	rig.rt.HoldReplacePod(func() { rig.conns.Remove(token) })

	const task = "Review the pull request at its head."
	rig.handle(reviewer, supervise.RequestDeliver{Claim: token, Task: task})
	rig.settle(reviewer)
	hold := record.MergeForwardMessage{Role: reviewer, Step: record.MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing,
		PullRequest: 42, Why: record.ConflictCheckNotGreen}
	row := mustOutboxRow(t, podUpdateIssue, hold, rig.clock.Now())
	held := heldMessage{issue: record.Issue{Key: podUpdateIssue, Tree: podUpdateIssue, Repo: podUpdateRepo, Phase: phase.Reviewing},
		token: token, role: reviewer, what: "the merge-forward hold of " + podUpdateIssue,
		message: hold.Message(podUpdateIssue, podUpdateRepo), attributes: []any{"row", row.ID},
		claimEnded: "ended", delivered: "delivered"}
	if err := rig.lane.deliverHeld(rig.ctx, row, held); !errors.Is(err, wait.ErrWaiting) || !routineWait(err) {
		t.Fatalf("the held message's attempt in the pod below the floor = %v, want a routine wait", err)
	}
	if sent := old.Prompts(); len(sent) != 0 {
		t.Fatalf("the reviewer in the pod below the floor was sent %+v, want nothing", sent)
	}
	if attempts, delivered := rig.listener.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("the held message was published %d times (%+v) to the reviewer in the pod below the floor, want none", attempts, delivered)
	}

	rig.tick()
	rig.awaitPosted(reviewer)
	if c := rig.claimOf(reviewer); c.UpdateRound != podUpdateRound {
		t.Fatalf("under limits that hold every opening back, the reviewer's pod is in round %q, want %s opened outside them", c.UpdateRound, podUpdateRound)
	}
	rig.signal(reviewer, "a1b2c3d")
	rig.awaitReplacement(1, "once the reviewer had answered")
	rig.driftsBy()
	rig.awaitSwept(reviewer, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.reportsNothingRunning(reviewer)
	rig.displacedInto(reviewer, podUpdateReplacementPod)
	rig.settle(reviewer)

	conn := rig.workers[reviewer]
	testwait.Eventually(t, "the reviewer's task to reach its process in the pod that replaced the old one", func() bool { return len(conn.Prompts()) > 0 })
	if sent := conn.Prompts(); len(sent) != 1 || !strings.Contains(sent[0].Message, task) {
		t.Fatalf("the reviewer in the new pod was sent %+v, want its task once", sent)
	}
	if sent := old.Prompts(); len(sent) != 0 {
		t.Fatalf("the reviewer's process in the old pod was sent %+v, want nothing", sent)
	}
	if err := rig.lane.deliverHeld(rig.ctx, row, held); err != nil {
		t.Fatalf("the held message's attempt in the new pod = %v, want it published", err)
	}
	if _, delivered := rig.listener.snapshot(); len(delivered) != 1 || delivered[0].message != held.message || delivered[0].topic != rig.roleTopic(reviewer) {
		t.Fatalf("delivered %+v, want the hold once to the reviewer's topic", delivered)
	}
	if c := rig.claimOf(reviewer); podOf(c.Locator) != podUpdateReplacementPod {
		t.Fatalf("the reviewer was told in pod %s, want the pod that replaced the old one, %s", podOf(c.Locator), podUpdateReplacementPod)
	}
}

func TestCustomReviewPodWaitsAreTargetedToTheCloneCapability(t *testing.T) {
	t.Parallel()
	deployment := planwords.Deployment{Roles: planwords.BuiltinRoles()}
	for _, role := range []string{"security-reviewer", "critic"} {
		deployment.Roles[role] = planwords.RoleDef{Name: role, Type: planwords.TypeReview}
	}
	for _, role := range []claim.Role{"security-reviewer", "critic", claim.RoleReviewer, claim.RoleTester} {
		pods := newReviewerPods(nil, sandbox.Contracts{Daemon: 310, Floor: 296, FirstFloor: 293, ReviewRoles: 305},
			deployment.ReviewsInOwnClone, quietLogger())
		pods.pods = scriptedPodContracts(sandbox.PodContract{Pod: "pod-a", Recorded: "300", Present: true}, true)
		c := supervise.Claim{Role: role, Issue: podUpdateIssue, State: supervise.StateReady}
		want := role == "security-reviewer" || role == "critic"
		if err := pods.waits(c); (err != nil) != want {
			t.Fatalf("%s waits = %v, want wait=%t above the unchanged general floor", role, err, want)
		}
		pods.pods = scriptedPodContracts(sandbox.PodContract{Pod: "pod-b", Recorded: "305", Present: true}, true)
		if err := pods.waits(c); err != nil {
			t.Fatalf("%s still waits at the clone capability: %v", role, err)
		}
	}
}

func TestHeldLandedMessagesWaitForCustomReviewCloneCapability(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			runner, sup, _ := runnerIn(t, phase.Step, "in_progress", publisher, quietLogger())
			deployment := planwords.Deployment{Roles: planwords.BuiltinRoles()}
			deployment.Roles[string(role)] = planwords.RoleDef{Name: string(role), Type: planwords.TypeReview}
			sup.deps.RoleCommits = deployment.CommitsInPhase
			pods := newReviewerPods(nil, sandbox.Contracts{Daemon: 310, Floor: 296, FirstFloor: 293, ReviewRoles: 305},
				deployment.ReviewsInOwnClone, quietLogger())
			pods.pods = scriptedPodContracts(sandbox.PodContract{Pod: "old-pod", Recorded: "300", Present: true}, true)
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
			held := heldMessage{issue: record.Issue{Key: live.Issue, Tree: live.Tree, Repo: "acme/widgets", Phase: phase.Step},
				token: token, role: role, what: "the held landed message", message: landed.Message(live.Issue, "acme/widgets"),
				attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered"}
			if err := runner.deliverHeld(t.Context(), row, held); !errors.Is(err, wait.ErrWaiting) || !routineWait(err) {
				t.Fatalf("%s's message in an old pod = %v, want a routine capability wait", role, err)
			}
			if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
				t.Fatalf("published %d times (%+v) into an incompatible pod, want none", attempts, delivered)
			}
			pods.pods = scriptedPodContracts(sandbox.PodContract{Pod: "new-pod", Recorded: "305", Present: true}, true)
			if err := runner.deliverHeld(t.Context(), row, held); err != nil {
				t.Fatalf("%s's message after replacement = %v", role, err)
			}
			if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].message != held.message {
				t.Fatalf("delivered %+v, want the landed message once", delivered)
			}
		})
	}
}
