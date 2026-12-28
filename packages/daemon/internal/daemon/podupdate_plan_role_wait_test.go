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
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
				Role: claim.RoleImplementer, State: supervise.StateQueued}); err != nil {
				t.Fatalf("create the claim of %s: %v", implementer, err)
			}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if _, err := st.PutClaim(ctx, supervise.Claim{Token: architect, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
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

func TestAWaitingStartOfAPlanReviewRoleWaitsForThePodsReviewCommits(t *testing.T) {
	t.Parallel()
	var unread error
	_, read := planRolesFixture(podUpdateIssue,
		map[claim.Role]stepplan.Type{"critic": stepplan.TypeReview, "prober": stepplan.TypeTesting}, &unread)
	waiting := []record.WaitingStart{{Role: "critic", Slot: "critic"}, {Role: "prober", Slot: "prober"}}
	made := belowReviewCommits(podUpdatePod)
	s := &supervision{log: quietLogger(), runtime: podRolesRuntime{Runtime: fake.NewRuntime(), podFacts: podFacts{made: made}}, supervisor: &supervisor{},
		planRole: read}
	reasonOf := func(role claim.Role) runtime.DriftReason {
		reason, _ := sandboxContracts().ReviewRolesGap(made, role)
		return reason
	}
	for _, tc := range []struct {
		issue string
		want  runtime.DriftReasons
	}{
		{podUpdateIssue, runtime.DriftReasons{reasonOf("critic")}},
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

func TestAWaitingStartThatPreparesItsTasksBranchWaitsForNoReviewCommits(t *testing.T) {
	t.Parallel()
	_, read := planRolesFixture(podUpdateIssue,
		map[claim.Role]stepplan.Type{"critic": stepplan.TypeReview, "auditor": stepplan.TypeReview}, nil)
	preparing := mustClaimToken(t, podUpdateIssue, "critic")
	waiting := []record.WaitingStart{
		{Role: "critic", Token: preparing, Slot: "critic"},
		{Role: "auditor", Token: mustClaimToken(t, podUpdateIssue, "auditor"), Slot: "auditor"},
	}
	prepares := func(_ context.Context, issue string, _ claim.Role, token claim.Token) (string, error) {
		if issue == podUpdateIssue && token == preparing {
			return claim.IssueBranch(podUpdateIssue), nil
		}
		return "", nil
	}
	made := belowReviewCommits(podUpdatePod)
	s := &supervision{log: quietLogger(), runtime: podRolesRuntime{Runtime: fake.NewRuntime(), podFacts: podFacts{made: made}},
		supervisor: &supervisor{deps: supervise.Deps{BranchPreparation: prepares}}, planRole: read}
	plans := s.readPodPlanRoles(t.Context(), podUpdateIssue, waiting, nil)
	if err := plans.err(); err != nil {
		t.Fatalf("the reading of %s failed: %v", podUpdateIssue, err)
	}
	auditor, _ := sandboxContracts().ReviewRolesGap(made, "auditor")
	if got, want := s.waitingStartDrift(podUpdateIssue, podUpdatePod, waiting, plans), (runtime.DriftReasons{auditor}); !slices.Equal(got, want) {
		t.Errorf("the waiting starts give %+v, want only the auditor's %+v: the critic's step prepares its task's branch, so it commits and reviews no recorded head", got, want)
	}
}

func TestAStartWhosePreparationCannotBeReadGivesNoReviewCommitsReason(t *testing.T) {
	t.Parallel()
	_, read := planRolesFixture(podUpdateIssue,
		map[claim.Role]stepplan.Type{"critic": stepplan.TypeReview, "prober": stepplan.TypeTesting}, nil)
	critic := mustClaimToken(t, podUpdateIssue, "critic")
	waiting := []record.WaitingStart{
		{Role: "critic", Token: critic, Slot: "critic"},
		{Role: "prober", Token: mustClaimToken(t, podUpdateIssue, "prober"), Slot: "prober"},
	}
	unread := errors.New("the store did not answer")
	var asked []claim.Token
	prepares := func(_ context.Context, _ string, _ claim.Role, token claim.Token) (string, error) {
		asked = append(asked, token)
		return "", unread
	}
	s := &supervision{log: quietLogger(), runtime: podRolesRuntime{Runtime: fake.NewRuntime(), podFacts: podFacts{made: belowReviewCommits(podUpdatePod)}},
		supervisor: &supervisor{deps: supervise.Deps{BranchPreparation: prepares}}, planRole: read}
	plans := s.readPodPlanRoles(t.Context(), podUpdateIssue, waiting, nil)
	if err := plans.err(); !errors.Is(err, unread) {
		t.Errorf("the reading failed with %v, want %v", err, unread)
	}
	if !slices.Equal(asked, []claim.Token{critic}) {
		t.Errorf("the reading asked which branch %v prepares, want only the critic's %s: the prober's role commits, so its branch cannot change the answer", asked, critic)
	}
	if got := s.waitingStartDrift(podUpdateIssue, podUpdatePod, waiting, plans); len(got) != 0 {
		t.Errorf("the waiting starts give %+v, want none: whether the critic's step prepares its branch is unread, and the prober commits", got)
	}
}

func TestAPlanReviewRoleInAnOlderPodOpensItsRoundByItsClaimsRole(t *testing.T) {
	t.Parallel()
	numbered := readyWorker("critic")
	numbered.agent = "critic-2"
	for _, tc := range []struct {
		name     string
		critic   podUpdateRole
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
			rig.s.reviewRolePods = newSupervision(rig.s.cfg, quietLogger(), rig.s.plan, rig.s.runtime, rig.sup, nil, nil).reviewRolePods
			rig.s.holdReviewDeliveries(rig.sup)
			if tc.launched != "" {
				rig.sweepsSettled(2)
				rig.wantNoRound("sweeps while the plan gives the critic the type " + string(tc.launched))
				typ.Store(stepplan.TypeReview)
				rig.clock.advance(time.Minute)
			}
			rig.sweepsSettled(1)
			rig.wantNoRound("a sweep while no delivery to the critic is held")
			heldDelivery(t, rig, rig.claimOf("critic"), outboxHoldSource(1), "a delivery")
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

func TestABootRoundIsNotEndedWhileTheRoleOfAWaitingStartCannotBeRead(t *testing.T) {
	t.Parallel()
	const olderReasons = "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	image := driftOf(runtime.DriftImage)
	slot := claim.Agent(claim.RoleImplementer)
	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles,
		Text: waitingStartReason(slot, checkerRole, checkerRole, runtime.PodLack{Role: true}, podUpdatePod)}}.String()
	byIssue := func(r *podUpdateRig) {
		r.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		r.rt.ScriptIssuePodDrift(podUpdateIssue, image)
	}
	for _, tc := range []struct {
		name      string
		member    podUpdateRole
		byIssue   bool
		planReads bool
		drift     func(*podUpdateRig)
	}{
		{"by claim", readyWorker(claim.RoleImplementer), false, true, func(r *podUpdateRig) { r.driftsBy(image) }},
		{"by issue", podlessMember(claim.RoleImplementer, supervise.StateLaunching, false), true, true, byIssue},
		{"by issue while the plan cannot be read", queuedRole(claim.RoleImplementer), true, false, byIssue},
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
			if !tc.planReads {
				if asked := rig.byIssueAsks(); len(asked) != 0 {
					t.Errorf("the runtime was asked to replace the pod by issue %+v, want nothing while the plan cannot be read", asked)
				}
				return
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
			if asked := rig.byIssueAsks(); tc.byIssue && len(asked) != 0 {
				t.Errorf("the runtime was asked to replace the pod by issue %+v, want nothing: the round's member holds an unanswered ask", asked)
			}
		})
	}
}

func TestADeclineIsNotReadAgainstTheWaitsOfAPlanThatCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), suspendedChecker())
	keyed := rig.startWaitsClaim(checkerRole, rig.tokens[claim.RoleImplementer], checkerWaits, true)
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.clock.advance(time.Minute)
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	read := rig.s.planRole
	rig.s.planRole = func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
		return record.PlanRole{}, false, errors.New("the store did not answer")
	}
	rig.sweepsSettled(2)
	rig.noRoundOver("while the plan cannot be read", claim.RoleImplementer)
	if notices := rig.podWaitHeldReasons(); len(notices) != 0 {
		t.Fatalf("the sweeps that could not read the plan told the controller %q, want nothing", notices)
	}

	rig.s.planRole = read
	rig.sweepsSettled(2)
	rig.noRoundOver("while a decline read after the start's wait began stands", claim.RoleImplementer)
	row := rig.startRow(checkerRole)
	if row.ID != keyed {
		t.Fatalf("the start of the checker queued on the issue is row %d, want the keyed agent's start, row %d", row.ID, keyed)
	}
	if _, err := rig.fenceTryIn(row, claim.Agent(claim.RoleImplementer), checkerRole); !errors.Is(err, runtime.ErrAwaitsPodUpdate) ||
		strings.HasPrefix(err.Error(), startWaitToldPrefix) {
		t.Fatalf("the try of the keyed agent's start answered %v, want a wait for the pod that tells nobody", err)
	}
	rig.wantPodWaitToldOnce("two sweeps once the plan reads and a try of the start at its fence", checkerRole)
}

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
