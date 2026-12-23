package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const podWaitRigRole = claim.Role("checker")

func (r *idleWakeRig) defineChecker(issue idleRigIssue) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue.key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: r.roleToken(issue, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: issue.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Make the change, then check it.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
		steps := []record.PlanStep{
			{Issue: issue.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
			{Issue: issue.key, Generation: 1, Task: "a", Position: 2, Role: string(podWaitRigRole), Type: "testing"},
		}
		if err := seedRunningPlan(ctx, tx, r.records, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps), nil,
			map[string]claim.Token{"a": r.roleToken(issue, claim.RoleImplementer)}); err != nil {
			return err
		}
		return r.records.PutPlanRoles(ctx, tx, issue.key, 1, 1, []record.PlanRole{{Issue: issue.key, Generation: 1, PlanVersion: 1,
			Role: string(podWaitRigRole), Type: "testing", Prompt: "You are the checker of " + issue.key + ". Check the work, then report pass or fail."}})
	}); err != nil {
		r.t.Fatalf("give %s the plan that names the checker: %v", issue.key, err)
	}
	r.restart()
	r.awaitListenerReady()
}

func (r *idleWakeRig) startChecker(issue idleRigIssue) {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key, record.SuperviseRequest{
		Op: "start", Tree: issue.key, Role: podWaitRigRole, Generation: 1, Task: "Check " + issue.key + ".",
	}, time.Now().UTC()))
}

func (r *idleWakeRig) startWaitsForPod(issue idleRigIssue) []string {
	r.t.Helper()
	var roles []string
	for _, start := range r.api.state().Issues[issue.key].StartWaitsForPod {
		roles = append(roles, string(start.Role))
	}
	return roles
}

func (r *idleWakeRig) claimOf(issue idleRigIssue, role claim.Role) bool {
	r.t.Helper()
	token := r.roleToken(issue, role)
	return slices.ContainsFunc(r.api.claims(), func(c api.OperatorClaim) bool { return string(c.Token) == string(token) })
}

func (r *idleWakeRig) releaseMarked(issue idleRigIssue) bool {
	r.t.Helper()
	var marked bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from issue_releases where issue = $1)`, issue.key).Scan(&marked); err != nil {
		r.t.Fatal(err)
	}
	return marked
}

func (r *idleWakeRig) podUID(issue idleRigIssue) string {
	pod, _ := r.kube.controllerSandboxPodOf(issue.pod)
	return pod.uid
}

func (r *idleWakeRig) livePodUID(issue idleRigIssue) string {
	r.t.Helper()
	uid := r.podUID(issue)
	if uid == "" {
		r.t.Fatalf("the pod of %s reads no uid, want the live pod that later reads are compared with", issue.key)
	}
	return uid
}

func (r *idleWakeRig) launcherConnections(issue idleRigIssue, uid string) int {
	r.t.Helper()
	accepted := fmt.Sprintf("(sandbox %s, role %s, pod %s)", issue.pod, issue.role, uid)
	connections := 0
	for _, line := range strings.Split(r.pods.log(), "\n") {
		if strings.Contains(line, "launcher: connected to the daemon at ") && strings.Contains(line, accepted) {
			connections++
		}
	}
	return connections
}

func (r *idleWakeRig) checkerStartTried(issue idleRigIssue) bool {
	r.t.Helper()
	var untried bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2 and attempts = 0)`, issue.key, string(podWaitRigRole)).Scan(&untried); err != nil {
		r.t.Fatal(err)
	}
	return !untried
}

func (r *idleWakeRig) countPodWaitHeld(issue idleRigIssue) func() int {
	r.t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create table if not exists pod_wait_held_told (issue text not null, reason text not null)`,
		`create or replace function pod_wait_held_told() returns trigger language plpgsql as $$
		begin
			if new.kind = 'controller_notice' and new.payload->>'kind' = 'pod-wait-held' then
				insert into pod_wait_held_told (issue, reason) values (new.issue, coalesce(new.payload->>'reason', ''));
			end if;
			return new;
		end $$`,
		`drop trigger if exists pod_wait_held_told on outbox`,
		`create trigger pod_wait_held_told after insert on outbox for each row execute function pod_wait_held_told()`,
	} {
		if _, err := r.pool.Exec(ctx, statement); err != nil {
			r.t.Fatalf("record the pod-wait-held notices: %v", err)
		}
	}
	return func() int {
		var told int
		if err := r.pool.QueryRow(ctx, `select count(*) from pod_wait_held_told where issue = $1`, issue.key).Scan(&told); err != nil {
			r.t.Fatal(err)
		}
		return told
	}
}

func (r *idleWakeRig) awaitUnownedReleasedThenStarted(issue idleRigIssue, role claim.Role, before string) {
	r.t.Helper()
	token := string(r.roleToken(issue, role))
	others := func() []string {
		return slices.DeleteFunc(r.claimLines(issue), func(line string) bool { return strings.HasPrefix(line, token+":") })
	}
	held := others()
	teardowns := r.logged(idleRigUnownedTeardown, map[string]string{"issue": issue.key})
	seen := "never read"
	defer func() {
		if r.t.Failed() {
			r.t.Logf("the pod of %s, as the wait last read it: %s", issue.key, seen)
			r.t.Log(r.diagnose())
		}
	}()
	var quieted time.Time
	idleRigEventually(r.t, "the pod of "+issue.key+" released with every claim of it but "+string(role)+"'s left as it was", func() bool {
		if time.Since(quieted) > 2*time.Second {
			quieted = time.Now()
			r.quietExcept(claim.Token(token))
		}
		if got := others(); !slices.Equal(got, held) {
			r.t.Fatalf("the claims of %s read\n  %s\nwant the ones it stood at\n  %s\nthis release stops no role and changes no claim",
				issue.key, strings.Join(got, "\n  "), strings.Join(held, "\n  "))
		}
		pod, sandbox, disk, uid := r.kube.pod(issue.pod), r.kube.sandbox(issue.pod) != nil, r.kube.disk(issue.pod), r.podUID(issue)
		seen = fmt.Sprintf("pod %t, sandbox %t, disk %t, uid %q", pod, sandbox, disk, uid)
		return !pod && !sandbox && !disk || uid != "" && uid != before
	})
	idleRigEventually(r.t, "the daemon's line of the teardown of "+issue.key+"'s pod "+before+" by the idle release of a pod no claim holds", func() bool {
		return r.logged(idleRigUnownedTeardown, map[string]string{"issue": issue.key}) > teardowns
	})
	idleRigEventually(r.t, "the "+string(role)+" of "+issue.key+" registered in a new pod", func() bool {
		uid := r.podUID(issue)
		return r.agents.role(issue.key, string(role)).Registered >= 1 && uid != "" && uid != before &&
			r.claimOf(issue, role) && idleRigWorking(r.api.claim(claim.Token(token)).State)
	})
}

func (r *idleWakeRig) quietExcept(token claim.Token) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		`update claims set updated_at = now() - interval '30 minutes'
		 where project = $1 and token <> $2`, r.project, string(token)); err != nil {
		r.t.Fatalf("back-date the project's claims but %s: %v", token, err)
	}
}

// awaitUnownedPass waits for a whole pass of the release of a pod no claim owns
// (releaseUnownedPods, which the daemon runs at each of the rig's ticks) to decide the issue's pod
// after the call. Each pass writes one line for the pod, whether it keeps the pod or releases it
// (releaseUnownedPod). The pass that writes the first such line after the call may have read the
// pod before it, so the wait ends at the second, whose pass began once the first had ended.
func (r *idleWakeRig) awaitUnownedPass(issue idleRigIssue) {
	r.t.Helper()
	decided := func() int {
		attributes := map[string]string{"issue": issue.key}
		return r.logged("unowned release: the pod is kept", attributes) +
			r.logged("unowned release: releasing an issue's pod, which no claim of it can use", attributes)
	}
	before := decided()
	idleRigEventually(r.t, "a whole pass of the release of a pod no claim owns to decide "+issue.key+"'s pod", func() bool {
		return decided() >= before+2
	})
}

// A pod built before a role of the issue's plan is kept until the idle release of a pod no claim
// holds (releaseUnownedPod) or the pod's update round ends it: the start of the role waits on its
// row and makes no claim, so no launch replaces the pod with the issue's disk under it.
//
//  1. A stopped role's work stays while the start waits: for three of the rig's ticks the pod
//     keeps its uid, no release is marked, the served issue names the checker in
//     startWaitsForPod, and no claim of the checker exists.
//  2. After the idle period, that release takes the pod, and the checker starts in a new pod.
//     That release has the pod's launcher read the disk first, so the pod is made quiet only once
//     its launcher is connected to the restarted daemon: a read made before then fails, and a
//     failed read keeps the pod for an hour (pods.DeclineUnreadRetry).
//  3. An operator's suspension keeps the pod past the idle period and is told once.
func TestAPodBuiltBeforeARoleIsKeptUntilMainsRuleOrItsRoundEndsIt(t *testing.T) {
	t.Parallel()
	waiting := func(t *testing.T, rig *idleWakeRig, issue idleRigIssue) {
		t.Helper()
		idleRigEventually(t, "the served issue "+issue.key+" naming the checker's start as waiting for its pod", func() bool {
			return slices.Contains(rig.startWaitsForPod(issue), string(podWaitRigRole))
		})
	}
	kept := func(t *testing.T, rig *idleWakeRig, issue idleRigIssue, uid string) {
		t.Helper()
		for tick := range 3 {
			rig.awaitUnownedPass(issue)
			if now := rig.podUID(issue); now != uid {
				t.Errorf("tick %d: the pod of %s is %q, want the pod %q kept", tick, issue.key, now, uid)
			}
			if rig.releaseMarked(issue) {
				t.Errorf("tick %d: a release of %s's pod is marked, want none", tick, issue.key)
			}
			if names := rig.startWaitsForPod(issue); !slices.Contains(names, string(podWaitRigRole)) {
				t.Errorf("tick %d: the served issue %s names %v as waiting for its pod, want the checker", tick, issue.key, names)
			}
			if rig.claimOf(issue, podWaitRigRole) {
				t.Errorf("tick %d: a claim of the checker on %s exists, want none while its start waits", tick, issue.key)
			}
		}
	}

	t.Run("AStoppedRolesWorkStaysWhileTheStartWaits", func(t *testing.T) {
		rig := newIdleWakeRig(t, nil, "a")
		issue := rig.issue("a")
		rig.stopRole(issue)
		uid := rig.livePodUID(issue)
		rig.defineChecker(issue)
		rig.startChecker(issue)
		idleRigEventually(t, "the first try of the checker's start on "+issue.key, func() bool {
			return rig.checkerStartTried(issue)
		})
		kept(t, rig, issue, uid)
	})

	t.Run("AfterTheIdlePeriodThePodIsReleasedAndTheRoleStartsInANewPod", func(t *testing.T) {
		rig := newIdleWakeRig(t, nil, "a")
		issue := rig.issue("a")
		rig.stopRole(issue)
		uid := rig.livePodUID(issue)
		connected := rig.launcherConnections(issue, uid)
		rig.defineChecker(issue)
		rig.startChecker(issue)
		waiting(t, rig, issue)
		idleRigEventually(t, "the launcher of "+issue.key+"'s pod connected to the restarted daemon", func() bool {
			return rig.launcherConnections(issue, uid) > connected
		})
		rig.quiet()
		rig.awaitUnownedReleasedThenStarted(issue, podWaitRigRole, uid)
		idleRigEventually(t, "the served issue "+issue.key+" naming no start waiting for its pod", func() bool {
			return len(rig.startWaitsForPod(issue)) == 0
		})
	})

	t.Run("AnOperatorsSuspensionKeepsThePodAndIsToldOnce", func(t *testing.T) {
		rig := newIdleWakeRig(t, nil, "a")
		issue := rig.issue("a")
		token := rig.token(issue)
		if status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil, true); status != http.StatusOK && status != http.StatusAccepted {
			t.Fatalf("the operator's suspension of %s = %d %s", token, status, body)
		}
		idleRigEventually(t, "the suspended implementer of "+issue.key+" recording no process", func() bool {
			suspended := rig.api.claim(token)
			return suspended.State == "suspended" && suspended.Locator == nil
		})
		uid := rig.livePodUID(issue)
		told := rig.countPodWaitHeld(issue)
		rig.defineChecker(issue)
		rig.startChecker(issue)
		waiting(t, rig, issue)
		rig.quiet()
		idleRigEventually(t, "the controller told of "+issue.key+"'s pod, which an operator's suspension holds", func() bool {
			rig.quiet()
			return told() >= 1
		})
		for tick := range 3 {
			rig.quiet()
			rig.awaitUnownedPass(issue)
			if now := rig.podUID(issue); now != uid {
				t.Errorf("tick %d: the pod of %s is %q, want the pod %q the operator's suspension keeps", tick, issue.key, now, uid)
			}
			if rig.releaseMarked(issue) {
				t.Errorf("tick %d: a release of %s's pod is marked, want none while an operator holds a claim of it", tick, issue.key)
			}
		}
		if n := told(); n != 1 {
			t.Errorf("the controller was told %d times of %s's pod, want once", n, issue.key)
		}
	})
}
