package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The walk reads a keyed agent's waiting start of a role the issue's plan defines by its slot, as
// the start itself reads it (roleWaitsForItsPod): the plan is `implementer:a prober:a`, whose role
// block defines prober, and the start of prober in the implementer's slot waits on its row. No pod
// is built with a launcher named prober, so the Sandbox runtime always answers that the pod lacks
// it. Where the pod holds the slot, the reading carries no reason; where it lacks the slot, the one
// reason of runtime.DriftRoles names the slot and not the prober.
//
// The fault it guards: the start waits for its slot, its update round replaces the pod, and a
// sweep that reads the start's row before its next try finds the fresh pod lacking prober and opens
// a second round over it, which asks every role of the issue to push and ends their processes,
// naming prober as what the pod was built without.
func TestTheWalkJudgesAKeyedStartOfARoleOfThePlanByItsSlotAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
		want  runtime.DriftReasons
	}{
		{"the pod holds the slot", map[claim.Role]string{"prober": "pod-1"}, nil},
		{"the pod lacks the slot", map[claim.Role]string{"prober": "pod-1", claim.RoleImplementer: "pod-1"},
			runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: waitingStartReason("prober", "pod-1", string(claim.RoleImplementer))}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			seedKeyedPlanRole(t, &outbox{pool: pool, records: records}, issue)
			st := outboxTreeStore(t, pool, issue.Tree)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Runtime = podRolesRuntime{Runtime: rt, lacks: tc.lacks}
			sup.deps.Store, sup.store = st, st
			implementer := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			if _, _, err := sup.Create(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil {
				t.Fatalf("create the claim of %s: %v", implementer, err)
			}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if err := st.PutClaim(ctx, supervise.Claim{Token: architect, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle,
				Locator: podUpdateLocator(architect, issue.Key, "pod-1")}); err != nil {
				t.Fatal(err)
			}
			waits := pods.StartWaitsForPodPrefix + "prober of " + issue.Key + ": the pod pod-1 was built without implementer, the slot of the claim's agent; its update round or its release replaces it"
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: implementer, Task: "Probe it.", Generation: 1}, time.Now())
			if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ($1, $2, $3, 1, now() + interval '1 day', $4)`, string(row.Kind), row.Issue, row.Payload, waits); err != nil {
				t.Fatalf("store the waiting start row of prober: %v", err)
			}
			s := &supervision{cfg: config.Config{Project: issue.Project}, plan: plan{project: "legion", clock: supervise.RealClock{}}, log: quietLogger(),
				runtime: sup.deps.Runtime, supervisor: sup, planRole: planRoleOf(st)}
			waiting, err := s.startsWaitingForPod(ctx, issue.Key)
			if err != nil {
				t.Fatalf("read the starts that wait for their pod: %v", err)
			}
			if got := waiting[issue.Key]; len(got) != 1 || got[0].Role != "prober" || got[0].Token != implementer {
				t.Fatalf("the starts that wait for the pod = %v, want the one start of prober as %s", got, implementer)
			}
			claims, err := sup.Claims(ctx)
			if err != nil {
				t.Fatalf("read the claims: %v", err)
			}
			drift := s.groupDrift(ctx, issue.Key, claims, waiting[issue.Key])
			if drift.reading != podRead || !slices.Equal(drift.reasons, tc.want) {
				t.Errorf("the sweep reads the pod as %+v, want the reasons %+v", drift, tc.want)
			}
			for _, reason := range drift.reasons {
				if strings.Contains(reason.Text, "without prober") {
					t.Errorf("the reason %q names prober as what the pod was built without, want only the slot", reason.Text)
				}
			}
		})
	}
}

// A keyed agent's claim re-roled to prober, a role the issue's plan defines, waits on its pod in
// the implementer's slot, launched with no start row. The walk reads the plan once for it
// (readPodPlanRoles) and judges the claim by its slot: where the pod holds the slot,
// awaitingRoleDrift adds no reason, though no pod is built with a launcher named prober; where the
// pod lacks the slot too, the notice of the wait (awaitingWaiters) names the slot alone. The
// control is the same claim where no plan defines prober, as for a role of the deployment: it adds
// the reason of its role and names both. A second keyed claim, re-roled to critic, waits on
// another pod: no reader of this pod judges it, so the reading does not ask for its role, and a
// failed read of it could hold nothing of this pod.
//
// The fault it guards: the walk judges the claim by the role of its step, so it opens a round over
// a fresh pod for a name no pod is built with, and tells the controller the pod lacks prober.
func TestTheWalkJudgesAClaimOfARoleOfThePlanThatWaitsOnItsPodByItsSlot(t *testing.T) {
	t.Parallel()
	token := keyedToken(t, claim.RoleImplementer)
	locator := awaitedLocator(token, podUpdatePod, 2)
	elsewhere := keyedToken(t, claim.RoleReviewer)
	other := awaitedLocator(elsewhere, "another-pod", 2)
	group := []supervise.Claim{{Token: token, Issue: podUpdateIssue, Role: "prober", AwaitsPod: &locator},
		{Token: elsewhere, Issue: podUpdateIssue, Role: "critic", AwaitsPod: &other}}
	for _, tc := range []struct {
		name    string
		planned bool
		reasons runtime.DriftReasons
		made    string
	}{
		{"the plan defines prober", true, nil, "without implementer"},
		{"control: no plan defines prober", false,
			runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: awaitingClaimReason(token, "prober", podUpdatePod)}},
			"without implementer, the slot of the claim's agent, and prober, the role of its step"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var asked []claim.Role
			read := func(_ context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
				asked = append(asked, role)
				return record.PlanRole{Issue: issue, Role: string(role)}, tc.planned && role == "prober", nil
			}
			plans := readPodPlanRoles(context.Background(), read, podUpdateIssue, podUpdatePod, group, nil)
			if !slices.Equal(asked, []claim.Role{"prober"}) || plans.err() != nil {
				t.Fatalf("the reading asked the plan for %v and failed with %v, want one read of prober that answers", asked, plans.err())
			}
			holdsSlot := podRolesRuntime{lacks: map[claim.Role]string{"prober": podUpdatePod}}
			if got := awaitingRoleDrift(holdsSlot, podUpdateIssue, podUpdatePod, group, plans); !slices.Equal(got, tc.reasons) {
				t.Errorf("over a pod that holds the slot, awaitingRoleDrift = %+v, want %+v", got, tc.reasons)
			}
			lacksSlot := podRolesRuntime{lacks: map[claim.Role]string{"prober": podUpdatePod, claim.RoleImplementer: podUpdatePod}}
			want := []podWaiter{{key: string(token), role: "prober", made: tc.made}}
			if got := awaitingWaiters(lacksSlot, podUpdateIssue, podUpdatePod, group, plans); !slices.Equal(got, want) {
				t.Errorf("over a pod that lacks the slot, awaitingWaiters = %+v, want %+v", got, want)
			}
		})
	}
}

// Two claims of the checker wait on a pod built before the deployment defined it: the checker's
// own claim, in its own slot, and a keyed agent's claim re-roled to the checker in the
// implementer's slot. The walk cannot read whether the issue's plan defines the checker. The keyed
// claim is judged by nothing in that reading, so it adds no reason and is told of nowhere; the
// checker's own claim needs no read, since its slot is its role, so it is judged by its role as on
// any reading: the notice of the wait names it, and a start of it in its own slot still gives its
// reason of runtime.DriftRoles.
//
// The fault it guards: a failed read of a role's plan, made for a wait in another slot, hides the
// waits of that role in its own slot, which no plan can change, so the controller is not told of
// them and the round they would open waits on a read that does not concern them.
func TestAFailedReadOfARoleLeavesItsWaitsInItsOwnSlotJudged(t *testing.T) {
	t.Parallel()
	keyed := keyedToken(t, claim.RoleImplementer)
	own := keyedToken(t, checkerRole)
	keyedLoc, ownLoc := awaitedLocator(keyed, podUpdatePod, 2), awaitedLocator(own, podUpdatePod, 2)
	group := []supervise.Claim{{Token: keyed, Issue: podUpdateIssue, Role: checkerRole, AwaitsPod: &keyedLoc},
		{Token: own, Issue: podUpdateIssue, Role: checkerRole, AwaitsPod: &ownLoc}}
	waiting := []record.WaitingClaim{{Token: keyed, Role: checkerRole}, {Token: own, Role: checkerRole}}
	read := func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
		return record.PlanRole{}, false, errors.New("the store did not answer")
	}
	plans := readPodPlanRoles(context.Background(), read, podUpdateIssue, podUpdatePod, group, waiting)
	if plans.err() == nil {
		t.Fatal("the reading of a plan whose read fails answers no error")
	}
	rt := podRolesRuntime{lacks: map[claim.Role]string{checkerRole: podUpdatePod}}
	want := []podWaiter{{key: string(own), role: checkerRole, made: "before the deployment defined checker"}}
	if got := awaitingWaiters(rt, podUpdateIssue, podUpdatePod, group, plans); !slices.Equal(got, want) {
		t.Errorf("awaitingWaiters = %+v, want the checker's own claim alone, %+v", got, want)
	}
	s := &supervision{log: quietLogger(), runtime: rt, supervisor: &supervisor{}, plan: plan{clock: supervise.RealClock{}}}
	wantReasons := runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: waitingStartReason(checkerRole, podUpdatePod, string(checkerRole))}}
	if got := s.waitingStartDrift(podUpdateIssue, podUpdatePod, waiting, plans); !slices.Equal(got, wantReasons) {
		t.Errorf("waitingStartDrift = %+v, want the reason of the start in the checker's own slot alone, %+v", got, wantReasons)
	}
}

// A round found open at the boot over drift that only drains, where a keyed agent's start of the
// checker waits on the pod in the implementer's slot, is not ended while the walk cannot read
// whether the issue's plan defines the checker: that read decides whether the start waits on the
// pod (runtime.JudgedRole), so the reading, by claim or by issue, decides nothing of the round
// (podDrift.plans, errBootPlanUnread), and the round keeps the reasons it recorded. Once the read
// answers that no plan defines the checker, the next sweep reads the start's reason and writes the
// round's reasons again with it.
//
// The fault it guards: a failed read is counted as no wait, so the boot's first reading ends the
// round as one over drift that drains, and the next sweep opens a new round over the same pod
// that asks every role to push again; by the issue, nothing opens a round again.
func TestABootRoundIsNotEndedWhileTheRoleOfAWaitingStartCannotBeRead(t *testing.T) {
	t.Parallel()
	const olderReasons = "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	image := driftOf(runtime.DriftImage)
	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles,
		Text: waitingStartReason(checkerRole, podUpdatePod, "checker, the role of its step")}}.String()
	for _, tc := range []struct {
		name   string
		member podUpdateRole
		drift  func(*podUpdateRig)
	}{
		{"by claim", readyWorker(claim.RoleImplementer), func(r *podUpdateRig) { r.driftsBy(image) }},
		{"by issue", suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon), func(r *podUpdateRig) {
			r.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			r.rt.ScriptIssuePodDrift(podUpdateIssue, image)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			member := tc.member
			member.round, member.reasons = podUpdateRound, olderReasons
			rig := podBuiltBeforeChecker(t, member)
			tc.drift(rig)
			rig.startWaitsAs(checkerRole, keyedToken(t, claim.RoleImplementer), checkerWaits)
			read := rig.s.planRole
			rig.s.planRole = func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
				return record.PlanRole{}, false, errors.New("the store did not answer")
			}
			rig.sweepsSettled(3)
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != olderReasons {
				t.Fatalf("after sweeps that could not read the plan, the implementer records round %q for %q, want the round %s kept open for %q",
					c.UpdateRound, c.UpdateReasons, podUpdateRound, olderReasons)
			}
			if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) != 0 {
				t.Fatalf("the sweeps wrote %d lines that end the boot round, want none while the plan cannot be read", len(ended))
			}

			rig.s.planRole = read
			rig.sweepsSettled(1)
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
				t.Errorf("once the plan reads, the implementer records reasons %q, want the round's reasons written again as %q, with no mark of a drift that breaks",
					c.UpdateReasons, want)
			}
			if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) != 0 {
				t.Errorf("the sweep wrote %d lines that end the boot round, want none: a start waits on the pod", len(ended))
			}
		})
	}
}

// A decline of the pod read after a keyed agent's start of the checker was queued, in the
// implementer's slot, and before the checker's own claim began to wait on the pod: once the walk
// reads the plan, the start dates the oldest wait, so the decline holds the round back and the
// controller is told of the claim once. While the walk cannot read whether the plan defines the
// checker, that start is dated nowhere, so the walk reads no decline against the waits and decides
// nothing: no round opens and nobody is told. Once the read answers, the sweep decides on the
// decline as usual.
//
// The fault it guards: a failed read leaves the start out of the waits the decline is read
// against, so the claim's later wait reads as the oldest, the decline as read before every wait,
// and the walk opens a round that asks every role to push while a decline read after the start's
// wait still stands.
func TestADeclineIsNotReadAgainstTheWaitsOfAPlanThatCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.startWaitsAs(checkerRole, keyedToken(t, claim.RoleImplementer), checkerWaits)
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.clock.advance(time.Minute)
	rig.wantCheckerWaitsUncharged("the operator's spawn", rig.operatorSpawns())
	read := rig.s.planRole
	rig.s.planRole = func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
		return record.PlanRole{}, false, errors.New("the store did not answer")
	}
	rig.sweepsSettled(2)
	rig.noRoundOver("while the plan cannot be read", claim.RoleImplementer)
	if notices := rig.podWaitHeldNotices(); len(notices) != 0 {
		t.Fatalf("the sweeps that could not read the plan told the controller %q, want nothing", notices)
	}

	rig.s.planRole = read
	rig.sweepsSettled(2)
	rig.noRoundOver("while a decline read after the start's wait began stands", claim.RoleImplementer)
	notices := rig.podWaitHeldNotices()
	if len(notices) != 1 {
		t.Fatalf("once the plan reads, the sweeps told the controller %d pod-wait-held notices (%q), want one", len(notices), notices)
	}
	for _, want := range []string{"checker", podUpdateIssue, podUpdatePod, "work that no branch or tag on origin holds"} {
		if !strings.Contains(notices[0], want) {
			t.Errorf("the notice %q does not name %q", notices[0], want)
		}
	}
}
