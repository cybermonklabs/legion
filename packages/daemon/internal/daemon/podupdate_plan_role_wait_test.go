package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The walk judges a legacy/injected alias start of a plan role by its actual slot, as the
// outbox does (roleWaitsForItsPod). This fixture deliberately puts prober on implementer's claim,
// rather than the prober claim a new `implementer:a prober:a` transition creates.
// A pod holding that alias slot needs no round; a missing slot names only the actual slot.
// Otherwise a replacement could cause a second round for resources the alias does not need.
func TestTheWalkJudgesAKeyedStartOfARoleOfThePlanByItsSlotAlone(t *testing.T) {
	t.Parallel()
	slot := claim.Agent(claim.RoleImplementer)
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
		want  runtime.DriftReasons
	}{
		{"the pod holds the slot", map[claim.Role]string{"prober": "pod-1"}, nil},
		{"the pod lacks the slot", map[claim.Role]string{"prober": "pod-1", claim.RoleImplementer: "pod-1"},
			runtime.DriftReasons{{Kind: runtime.DriftRoles,
				Text: "start of implementer waits for pod pod-1, built without implementer, the slot of the claim's agent"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			seedKeyedPlanRole(t, &outbox{pool: pool, records: records, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}, issue)
			st := outboxTreeStore(t, pool, issue.Tree)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Runtime = podRolesRuntime{Runtime: rt, podFacts: podFacts{lacks: tc.lacks}}
			sup.deps.Store, sup.store = st, st
			implementer := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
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
			if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since)
				values ($1, $2, $3, 1, now() + interval '1 day', $4, now())`, string(row.Kind), row.Issue, row.Payload, waits); err != nil {
				t.Fatalf("store the waiting start row of prober: %v", err)
			}
			s := &supervision{cfg: config.Config{Project: issue.Project}, plan: plan{project: "legion"}, log: quietLogger(),
				runtime: sup.deps.Runtime, supervisor: sup, planRole: planRoleOf(st)}
			waiting, err := s.startsWaitingForPod(ctx)
			if err != nil {
				t.Fatalf("read the starts that wait for their pod: %v", err)
			}
			if got := waiting[issue.Key]; len(got) != 1 || got[0].Role != "prober" || got[0].Slot != slot {
				t.Fatalf("the starts that wait for the pod = %v, want the one start of prober in the slot %s", got, slot)
			}
			claims, err := sup.EveryClaimOfProject(ctx)
			if err != nil {
				t.Fatalf("read the claims: %v", err)
			}
			drift := s.groupDrift(ctx, issue.Key, claims, "pod-1", waiting[issue.Key])
			if drift.reading != podRead || !slices.Equal(drift.reasons, tc.want) {
				t.Errorf("the sweep reads the pod as %+v, want the reasons %+v", drift, tc.want)
			}
			for _, reason := range drift.reasons {
				if strings.Contains(reason.Text, "prober") {
					t.Errorf("the reason %q names prober, want only the slot", reason.Text)
				}
			}
		})
	}
}

// Two starts of the checker wait on a pod built before the deployment defined it: one in the
// checker's own slot, and a keyed agent's in the implementer's slot. The walk cannot read whether
// the issue's plan defines the checker. The keyed start is judged by nothing in that reading, so it
// adds no reason; the start in the checker's own slot needs no read, since its slot is its role, so
// it is judged by its role as on any reading and gives its reason of runtime.DriftRoles. The pod
// lacks every review role's commits too, so the reading asks whether the checker is a review role
// as well, through the same one read of its role, which fails: it gives no reason of the review
// commits.
//
// The fault it guards: a failed read of a role's plan, made for a wait in another slot, hides the
// waits of that role in its own slot, which no plan can change, so the round they would open waits
// on a read that does not concern them.
func TestAFailedReadOfARoleLeavesItsWaitsInItsOwnSlotJudged(t *testing.T) {
	t.Parallel()
	own := claim.Agent(checkerRole)
	waiting := []record.WaitingStart{{Role: checkerRole, Slot: claim.Agent(claim.RoleImplementer)}, {Role: checkerRole, Slot: own}}
	var asked []claim.Role
	read := func(_ context.Context, _ string, role claim.Role) (record.PlanRole, bool, error) {
		asked = append(asked, role)
		return record.PlanRole{}, false, errors.New("the store did not answer")
	}
	rt := podRolesRuntime{podFacts: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}, made: belowReviewCommits(podUpdatePod)}}
	// The supervision as the daemon composes it: its runtime, its reader of a role of a plan and
	// its configuration, which defines no role of its own (newSupervision, openSupervision).
	s := &supervision{log: quietLogger(), runtime: rt, supervisor: &supervisor{}, planRole: read}
	plans := s.readPodPlanRoles(context.Background(), podUpdateIssue, waiting, nil)
	if plans.err() == nil || !slices.Equal(asked, []claim.Role{checkerRole}) {
		t.Fatalf("the reading asked the plan for %v and failed with %v, want one read of the checker, which fails", asked, plans.err())
	}
	want := runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: waitingStartReason(own, checkerRole, checkerRole, runtime.PodLack{Role: true}, podUpdatePod)}}
	if got := s.waitingStartDrift(podUpdateIssue, podUpdatePod, waiting, plans); !slices.Equal(got, want) {
		t.Errorf("waitingStartDrift = %+v, want the reason of the start in the checker's own slot alone, %+v", got, want)
	}
}

// A start of a role of type review the issue's plan defines that waits on the issue's pod, which
// lacks the role-init that prepares its recorded review commits, waits on it for that reason, as a
// review role of the deployment does (readPodPlanRoles reads whether its role reviews a recorded
// head on the issue, waitReasons). The plan's role of type testing over the deployment's review
// role of its name gives no such reason, and on an issue whose plan defines neither role the
// deployment's types decide. A read of the role's definition that fails gives no such reason and is
// the reading's error.
func TestAWaitingStartOfAPlanReviewRoleWaitsForThePodsReviewCommits(t *testing.T) {
	t.Parallel()
	var unread error
	_, read := planRolesFixture(podUpdateIssue, nil,
		map[claim.Role]stepplan.Type{"critic": stepplan.TypeReview, "prober": stepplan.TypeTesting}, &unread)
	waiting := []record.WaitingStart{{Role: "critic", Slot: "critic"}, {Role: "prober", Slot: "prober"}}
	made := belowReviewCommits(podUpdatePod)
	s := &supervision{log: quietLogger(), runtime: podRolesRuntime{Runtime: fake.NewRuntime(), podFacts: podFacts{made: made}}, supervisor: &supervisor{},
		planRole: read, cfg: deployedRoles(map[claim.Role]stepplan.Type{"prober": stepplan.TypeReview})}
	reasonOf := func(role claim.Role) runtime.DriftReason {
		reason, _ := sandboxContracts().ReviewRolesGap(made, role)
		return reason
	}
	for _, tc := range []struct {
		issue string
		want  runtime.DriftReasons
	}{
		{podUpdateIssue, runtime.DriftReasons{reasonOf("critic")}},
		{"LEGION-999", runtime.DriftReasons{reasonOf("prober")}},
	} {
		plans := s.readPodPlanRoles(t.Context(), tc.issue, waiting, nil)
		if err := plans.err(); err != nil {
			t.Fatalf("the reading of %s failed: %v", tc.issue, err)
		}
		if got := s.waitingStartDrift(tc.issue, podUpdatePod, waiting, plans); !slices.Equal(got, tc.want) {
			t.Errorf("the waiting starts of %s give %+v, want %+v", tc.issue, got, tc.want)
		}
	}
	unread = errors.New("the store did not answer")
	plans := s.readPodPlanRoles(t.Context(), podUpdateIssue, waiting, nil)
	if err := plans.err(); !errors.Is(err, unread) {
		t.Errorf("the reading with the plan unread failed with %v, want %v", err, unread)
	}
	if got := s.waitingStartDrift(podUpdateIssue, podUpdatePod, waiting, plans); len(got) != 0 {
		t.Errorf("the waiting starts with the plan unread give %+v, want none", got)
	}
}

// deployedRoles is the configuration of a deployment that defines each role of deployed, of its
// type, as a supervision reads the deployment's roles (config.Config.Deployment).
func deployedRoles(deployed map[claim.Role]stepplan.Type) config.Config {
	var cfg config.Config
	for role, typ := range deployed {
		cfg.Roles = append(cfg.Roles, config.Role{Name: role, Type: typ})
	}
	return cfg
}

// A claim of a role of type review that the issue's plan defines, whose process runs in an issue
// pod made below the review-commits capability, opens that pod's update round by the claim's role
// and the plan in force at the sweep: its machine and the delivery gate judge the role so
// (supervise's roleCommits, reviewRolePods.waits) and hold its tasks and held messages until a
// pod whose role-init prepares its recorded review commits runs it. A numbered agent of the plan's
// critic is judged by the critic, though its slot, critic-2, names no role; and a critic launched
// while the plan gave it the type testing, whose next version makes it a review role, is judged by
// the type in force, though its launch read the other. While the plan gives it the type testing,
// no round opens.
//
// The fault it guards: the sweep leaves the reason of a claim with a process to the runtime's
// drift, which reads the slot's name and the answer its launch kept, so it finds no review role in
// critic-2 and keeps the critic's launch's answer, and no round opens to free the held task.
func TestAPlanReviewRoleInAnOlderPodOpensItsRoundByItsClaimsRole(t *testing.T) {
	t.Parallel()
	numbered := readyWorker("critic")
	numbered.agent = "critic-2"
	for _, tc := range []struct {
		name   string
		critic podUpdateRole
		// launched is the type the plan gives the critic over the first sweeps, before its version
		// that makes it a review role; "" for a review role from the start.
		launched stepplan.Type
	}{
		{name: "a numbered agent of the plan's review role", critic: numbered},
		{name: "a role the plan makes a review role after its launch", critic: readyWorker("critic"), launched: stepplan.TypeTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			made := belowReviewCommits(podUpdatePod)
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: made}}, readyWorker(claim.RoleImplementer), tc.critic)
			var typ atomic.Value
			typ.Store(stepplan.TypeReview)
			if tc.launched != "" {
				typ.Store(tc.launched)
			}
			rig.s.planRole = func(_ context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
				if issue != podUpdateIssue || role != "critic" {
					return record.PlanRole{}, false, nil
				}
				return record.PlanRole{Issue: issue, Role: "critic", Type: typ.Load().(stepplan.Type), Prompt: "# critic"}, true, nil
			}
			if tc.launched != "" {
				rig.sweepsSettled(2)
				rig.wantNoRound("sweeps while the plan gives the critic the type " + string(tc.launched))
				typ.Store(stepplan.TypeReview)
				rig.clock.advance(time.Minute)
			}
			rig.sweepsSettled(1)
			reason, lacks := sandboxContracts().ReviewRolesGap(made, "critic")
			if !lacks {
				t.Fatalf("a pod made at %s lacks no review commits, so the case proves nothing", made.Recorded)
			}
			for _, role := range []claim.Role{claim.RoleImplementer, "critic"} {
				if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateReasons != reason.Text {
					t.Errorf("the %s records round %q for %q, want the round %s for %q", role, c.UpdateRound, c.UpdateReasons, podUpdateRound, reason.Text)
				}
			}
		})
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
	slot := claim.Agent(claim.RoleImplementer)
	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles,
		Text: waitingStartReason(slot, checkerRole, checkerRole, runtime.PodLack{Role: true}, podUpdatePod)}}.String()
	for _, tc := range []struct {
		name   string
		member podUpdateRole
		drift  func(*podUpdateRig)
	}{
		{"by claim", readyWorker(claim.RoleImplementer), func(r *podUpdateRig) { r.driftsBy(image) }},
		// The operator's suspension holds the pod (roundPodEnds), so the sweep once the plan reads
		// does not replace the pod by issue and end the round in the same tick after
		// podlessBootReading writes the round's reasons again.
		{"by issue", suspendedRole(claim.RoleImplementer, supervise.SuspendedByOperator), func(r *podUpdateRig) {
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
			rig.startWaitsClaim(checkerRole, rig.tokens[claim.RoleImplementer], checkerWaits, true)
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
// reads the plan, the start dates the oldest wait, so the decline holds the round back. While the
// walk cannot read whether the plan defines the checker, that start is dated nowhere, so the walk
// reads no decline against the waits and decides nothing: no round opens and nobody is told. Once
// the read answers, the sweep decides on the decline as usual: no round opens, and the walk tells
// the issue's architect once of the waits the decline holds back (tellWaitHeld). The checker's claim
// records the pod, so the walk owns it (walkOwnsPod): a try of the start at its fence, in the
// implementer's slot and with the idle release on, reads the plan, waits on the pod and tells
// nothing of the wait (outbox's podlessWaitNotice), though the decline holds the pod against that
// release, so the architect is still told once.
//
// The fault it guards: a failed read leaves the start out of the waits the decline is read
// against, so the claim's later wait reads as the oldest, the decline as read before every wait,
// and the walk opens a round that asks every role to push while a decline read after the start's
// wait still stands.
func TestADeclineIsNotReadAgainstTheWaitsOfAPlanThatCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	keyed := rig.startWaitsClaim(checkerRole, rig.tokens[claim.RoleImplementer], checkerWaits, true)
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
	if notices := rig.podWaitHeldReasons(); len(notices) != 0 {
		t.Fatalf("the sweeps that could not read the plan told the architect %q, want nothing", notices)
	}

	rig.s.planRole = read
	rig.sweepsSettled(2)
	rig.noRoundOver("while a decline read after the start's wait began stands", claim.RoleImplementer)
	row := rig.startRow(checkerRole)
	if row.ID != keyed {
		t.Fatalf("the start of the checker queued on the issue is row %d, want the keyed agent's start, row %d", row.ID, keyed)
	}
	if _, err := rig.fenceTryIn(row, claim.Agent(claim.RoleImplementer), checkerRole, true); !errors.Is(err, runtime.ErrAwaitsPodUpdate) ||
		strings.HasPrefix(err.Error(), startWaitToldPrefix) {
		t.Fatalf("the try of the keyed agent's start answered %v, want a wait for the pod that tells nobody", err)
	}
	rig.wantPodWaitToldOnce("two sweeps once the plan reads and a try of the start at its fence", checkerRole)
}

// podWaitHeldReasons is the reason of each pod-wait-held notice to the architect the rig's sweeps wrote,
// oldest first.
func (r *podUpdateRig) podWaitHeldReasons() []string {
	r.t.Helper()
	var reasons []string
	for _, notice := range r.notices() {
		if notice.Kind == record.PodWaitHeldNotice {
			reasons = append(reasons, notice.Reason)
		}
	}
	return reasons
}
