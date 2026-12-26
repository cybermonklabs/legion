package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAReviewerWaitingAtA64DigitHeadOpensTheRoundOfAPodBelowTheSHA256ReviewHeadsEntry(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPISHA256ReviewHeads()
	for _, tc := range []struct {
		name   string
		made   sandbox.PodContract
		digits int
		waits  bool
	}{
		{name: "a 64-digit head and a pod made below the entry", made: madeAt(entry - 1), digits: 64, waits: true},
		{name: "a 64-digit head and a pod recording no maker", made: madeWithNoRecord, digits: 64, waits: true},
		{name: "a 40-digit head and a pod made below the entry", made: madeAt(entry - 1), digits: 40},
		{name: "a 64-digit head and a pod made at the entry", made: madeAt(entry), digits: 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: tc.made}})
			waiting := waitingOn(t, claim.RoleReviewer, podUpdatePod, "", true)
			waiting.ReviewLaunchHead, waiting.AwaitsPodSince = strings.Repeat("c", tc.digits), podUpdateStart
			rig.rt.ScriptPodDrift(waiting.Token)
			s, rt := rig.s, rig.s.runtime
			group := []supervise.Claim{waiting}

			drift := s.groupDrift(rig.ctx, podUpdateIssue, group, podUpdatePod, nil)
			waiters := s.waitingRoles(podUpdateIssue, podUpdatePod, group, nil, podPlanRoles{}, nil)
			since := waitBegan(rt, podUpdateIssue, podUpdatePod, group, nil, podPlanRoles{}, nil)

			if drift.reading != podRead {
				t.Fatalf("groupDrift reads the pod as %d, want podRead", drift.reading)
			}
			reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: sha256ReviewHeadsFakeReason(podUpdatePod)}
			if !tc.waits {
				if slices.Contains(drift.reasons, reason) || len(waiters) != 0 || !since.IsZero() {
					t.Fatalf("groupDrift = %+v, waitingRoles = %+v, waitBegan = %s; want no wait over a pod that can prepare the review",
						drift.reasons, waiters, since)
				}
				return
			}
			if !slices.Contains(drift.reasons, reason) || !drift.reasons.OpensRound() {
				t.Fatalf("groupDrift = %+v, want the reason %+v, which opens the pod's round", drift.reasons, reason)
			}
			want := []podWaiter{{role: claim.RoleReviewer, slot: waiting.Slot(), reviewCommits: true}}
			if !slices.Equal(waiters, want) {
				t.Fatalf("waitingRoles = %+v, want %+v", waiters, want)
			}
			if !since.Equal(podUpdateStart) {
				t.Fatalf("waitBegan = %s, want the reviewer's wait since %s", since, podUpdateStart)
			}
		})
	}
}

func TestABootReadingGivesAPodBelowTheSHA256ReviewHeadsEntryTheReviewersWait(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: madeAt(api.DaemonAPISHA256ReviewHeads() - 1)}})
	waiting := waitingOn(t, claim.RoleReviewer, podUpdatePod, podUpdateRound, true)
	waiting.ReviewLaunchHead = strings.Repeat("d", 64)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptIssuePodDrift(podUpdateIssue)
	reader := rig.s.runtime.(runtime.IssuePodDriftReader)
	reasons, err := rig.s.bootIssuePodDrift(rig.ctx, reader, podUpdateIssue, []supervise.Claim{waiting}, podUpdateRound, podUpdatePod, nil)
	reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: sha256ReviewHeadsFakeReason(podUpdatePod)}
	if err != nil || !slices.Contains(reasons, reason) {
		t.Fatalf("the boot reading = %+v, %v; want the reason %+v", reasons, err, reason)
	}
}

func TestR44TesterWaitingForReviewObjectsOpensItsPodRound(t *testing.T) {
	t.Parallel()
	const (
		task = "check"
		head = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		pull = 41
	)
	entry := api.DaemonAPISHA256ReviewHeads()
	for _, tc := range []struct {
		name  string
		made  sandbox.PodContract
		waits bool
	}{
		{name: "pod below the entry", made: madeAt(entry - 1), waits: true},
		{name: "pod at the entry", made: madeAt(entry)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: tc.made}})
			ctx := rig.ctx
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			rig.sup.deps.TaskClaim = rig.st.HasTaskClaim
			rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: podUpdateProject, prompts: composer, appOwners: noAppOwners, runtimeName: "kubernetes"}
			take, err := rig.st.ReserveTaskTake(ctx, podUpdateIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := rig.st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			placement := report.Placement{Workspace: "worktree", PlaceKey: podUpdateIssue + "/" + task,
				Repository: podUpdateRepo, Revision: head, PullRequest: pull}
			client := &keyedTaskRoundDispatch{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun}, placement: placement}
			w := &workflowRuntime{pool: rig.pool, bootStore: rig.st, projectID: podUpdateProject, dispatchProject: "LEGION", dispatch: client, outbox: rig.lane}
			snapshot := dispatch.WorkflowSnapshot{Issue: podUpdateIssue, Project: "LEGION", Open: true,
				PullRequests: []dispatch.WorkflowPull{{Repository: podUpdateRepo, Number: pull, Head: head}},
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
					Definition: dispatch.WorkflowTask{ID: task, Agent: task, Role: string(claim.RoleTester),
						Workspace: &placement.Workspace, Repository: podUpdateRepo, PullRequest: pull}}}}
			slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}

			token := mustClaimToken(t, podUpdateIssue, claim.Role(task))
			rig.tokens[claim.RoleTester] = token
			rig.rt.ScriptPodRepository(token, podUpdateRepo)
			pod := awaitedLocator(token, podUpdatePod, 1)
			wantReason := sha256ReviewHeadsFakeReason(podUpdatePod)
			if tc.waits {
				rig.rt.ScriptSpawn(fake.SpawnResult{Err: &runtime.AwaitingPodRound{Pod: pod, Reason: wantReason}})
			} else {
				rig.rt.ScriptSpawn(fake.SpawnResult{Locator: pod})
			}
			startErr := w.launchSelectedTask(ctx, snapshot, slot)
			spawns := rig.rt.CallsOf("Spawn")
			if len(spawns) != 1 {
				t.Fatalf("tester spawn calls = %d, want one (launch returned %v)", len(spawns), startErr)
			}
			if spec := spawns[0].Spec; spec.Role != claim.RoleTester || spec.Checkout.RequestID == "" || spec.Checkout.ReviewHead != head {
				t.Fatalf("spawn role = %s, checkout = %+v, want a tester with a confirmed checkout at review head %s", spec.Role, spec.Checkout, head)
			}
			m, unpin, found, err := rig.sup.MachineOf(ctx, token)
			if err != nil || !found {
				t.Fatalf("load the tester's machine: found %t, %v", found, err)
			}
			defer unpin()
			c := m.Claim()
			if tc.waits {
				if !errors.Is(startErr, runtime.ErrAwaitingPodRound) || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
					t.Fatalf("tester launch answered %v, process = %+v, awaits = %+v, want a wait on pod %s before starting a process",
						startErr, c.Locator, c.AwaitsPod, podUpdatePod)
				}
			} else if startErr != nil || podOf(c.Locator) != podUpdatePod || c.AwaitsPod != nil {
				t.Fatalf("tester launch answered %v, process = %+v, awaits = %+v, want a process in compatible pod %s",
					startErr, c.Locator, c.AwaitsPod, podUpdatePod)
			}

			rig.tick()
			rig.settleAll()
			if !slices.ContainsFunc(rig.rt.CallsOf("PodDrift"), func(call fake.Call) bool {
				return call.Pod.Claim == token && podOf(call.Pod.Locator) == podUpdatePod
			}) {
				t.Fatalf("the sweep did not read drift for the tester's pod %s", podUpdatePod)
			}
			opened, found, err := rig.st.ReadClaim(ctx, token)
			if err != nil || !found {
				t.Fatalf("read the tester's stored claim after the sweep: found %t, %v", found, err)
			}
			if !tc.waits {
				if opened.UpdateRound != "" {
					t.Fatalf("the compatible pod records update round %q, want none", opened.UpdateRound)
				}
				return
			}
			if opened.UpdateRound != podUpdateRound || !strings.Contains(opened.UpdateReasons, wantReason) {
				t.Fatalf("the waiting tester records update round %q for %q, want %q for %q (recorded review head %q)",
					opened.UpdateRound, opened.UpdateReasons, podUpdateRound, wantReason, opened.ReviewLaunchHead)
			}
		})
	}
}

func TestR44TesterWaitingForReviewObjectsOpensOnlyItsDedicatedPodRound(t *testing.T) {
	t.Parallel()
	const task = "check"
	head := strings.Repeat("c", 64)
	for _, tc := range []struct {
		name      string
		livePod   string
		wantRound string
	}{
		{name: "awaited pod still live", livePod: podUpdateKeyedPod, wantRound: "pod:" + podUpdateKeyedPod},
		{name: "same sandbox with a replacement pod", livePod: podUpdateReplacementPod},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: madeAt(api.DaemonAPISHA256ReviewHeads() - 1)}},
				readyWorker(claim.RoleImplementer))
			ctx := rig.ctx
			name := keyedSandboxOf(t)
			rt := dedicatedSHA256ReviewHeadsRuntime{podRolesRuntime: rig.s.runtime.(podRolesRuntime), name: name, livePod: tc.livePod}
			rig.s.runtime, rig.sup.deps.Runtime = rt, rt
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: podUpdateProject, prompts: composer, appOwners: noAppOwners, runtimeName: "kubernetes"}
			token := mustClaimToken(t, podUpdateIssue, claim.Role(task))
			rig.tokens[claim.RoleTester] = token
			if err := rig.st.AdmitTaskClaim(ctx, supervise.Claim{Token: token, Role: claim.RoleTester, State: supervise.StateQueued,
				Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue}); err != nil {
				t.Fatal(err)
			}
			m, unpin, found, err := rig.sup.MachineOf(ctx, token)
			if err != nil || !found {
				t.Fatalf("load the tester's machine: found %t, %v", found, err)
			}
			defer unpin()
			awaited := awaitedLocator(token, podUpdateKeyedPod, 1)
			awaited.Sandbox.Name = name
			wantReason := sha256ReviewHeadsFakeReason(podUpdateKeyedPod)
			rig.rt.ScriptPodRepository(token, podUpdateRepo)
			rig.rt.ScriptSpawn(fake.SpawnResult{Err: &runtime.AwaitingPodRound{Pod: awaited, Reason: wantReason}})
			placement := report.Placement{Workspace: "pod", PlaceKey: podUpdateIssue + "/" + task,
				Repository: podUpdateRepo, PullRequest: 41, Revision: head}
			bound := withTaskLaunch(ctx, taskLaunchSpec{Task: task, Placement: placement, CheckoutRequestID: "confirmed-checkout",
				Definition: dispatch.WorkflowTask{ID: task, Role: string(claim.RoleTester)}})
			if err := m.StartTaskProcess(bound, nil); !errors.Is(err, runtime.ErrAwaitingPodRound) {
				t.Fatalf("the tester launch returned %v, want a wait for its dedicated pod", err)
			}
			if c := m.Claim(); c.Locator != nil || podOf(c.AwaitsPod) != podUpdateKeyedPod ||
				c.AwaitsPod.Sandbox.Name != name || c.ReviewLaunchHead != head {
				t.Fatalf("the tester records process %+v, awaited pod %+v, review head %q, want a wait on %s/%s at head %s",
					c.Locator, c.AwaitsPod, c.ReviewLaunchHead, name, podUpdateKeyedPod, head)
			}

			rig.tick()
			rig.settleAll()
			reads := rig.rt.CallsOf("PodDrift")
			for _, pod := range []string{podUpdatePod, podUpdateKeyedPod} {
				if !slices.ContainsFunc(reads, func(call fake.Call) bool { return podOf(call.Pod.Locator) == pod }) {
					t.Fatalf("the sweep did not read drift for pod %s", pod)
				}
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" || c.State != supervise.StateReady || podOf(c.Locator) != podUpdatePod {
				t.Errorf("the shared implementer records round %q, state %s, pod %q, want no round and ready in %s",
					c.UpdateRound, c.State, podOf(c.Locator), podUpdatePod)
			}
			c, found, err := rig.st.ReadClaim(ctx, token)
			if err != nil || !found {
				t.Fatalf("read the tester's stored claim after the sweep: found %t, %v", found, err)
			}
			if c.UpdateRound != tc.wantRound {
				t.Fatalf("the waiting tester records update round %q, want %q", c.UpdateRound, tc.wantRound)
			}
			if tc.wantRound != "" && !strings.Contains(c.UpdateReasons, wantReason) {
				t.Fatalf("the dedicated pod's round records reasons %q, want %q", c.UpdateReasons, wantReason)
			}
		})
	}
}

type dedicatedSHA256ReviewHeadsRuntime struct {
	podRolesRuntime
	name    string
	livePod string
}

func (r dedicatedSHA256ReviewHeadsRuntime) PodLacksSHA256ReviewHeadsFor(pod runtime.Known) (runtime.DriftReason, bool) {
	loc := pod.Locator
	if pod.Validate() != nil || loc == nil || loc.Sandbox == nil || loc.Sandbox.Name != r.name || loc.Sandbox.PodUID != r.livePod {
		return runtime.DriftReason{}, false
	}
	return runtime.DriftReason{Kind: runtime.DriftRoles, Text: sha256ReviewHeadsFakeReason(r.livePod)}, true
}
