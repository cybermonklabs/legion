package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// subOwner seeds and restores the live claim of a task's sub-owner on the rig's issue: an agent of
// its own, named agent, whose claim's role is sub-owner (claim.RoleSubOwner), idle in its own
// session and process in the issue's pod, as quiet as the rest of the pod.
func (r *idleRig) subOwner(t *testing.T, agent claim.Agent) *supervise.Machine {
	t.Helper()
	ctx := context.Background()
	token, err := claim.AgentToken("legion", r.issue.Key, agent)
	if err != nil {
		t.Fatal(err)
	}
	locator, err := r.rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleSubOwner})
	if err != nil {
		t.Fatalf("mint a locator for %s: %v", agent, err)
	}
	stored := supervise.Claim{Token: token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
		Role: claim.RoleSubOwner, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle,
		Locator: &locator, Session: "ses-" + string(agent), SessionFile: "/tmp/" + string(agent) + ".jsonl",
		PluginContract: api.DaemonAPIVersion()}
	if err := r.st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("seed the claim of %s: %v", agent, err)
	}
	if _, err := r.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the claim of %s: %v", agent, err)
	}
	if _, err := r.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now() - interval '25 minutes', activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where token = $1`, string(token)); err != nil {
		t.Fatalf("backdate the claim of %s: %v", agent, err)
	}
	machine, ok := r.sup.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	return machine
}

// The sub-owner of a task is an agent of its own, so an issue whose plan has two tasks with
// sub-owners holds two claims of one role, sub-owner-f's and sub-owner-g's, in its pod. One idle
// release suspends both with the implementer, each by its own token, and records each claim it
// suspended. The wake of each claim after the release, taken as the workflow takes a role
// message's wake (wakeReleased: the resume, then the start that carries the wake's task), resumes
// that claim in its own session: the runtime resumes sub-owner-f's session file under
// sub-owner-f's claim and sub-owner-g's under sub-owner-g's. The control is the mark keyed by role
// that 20261203182606_release_suspends_claims replaced, with a wake's resume open for each role:
// the release records no claim of the role sub-owner, and the second claim's wake takes no resume
// of its own, so the second claim is not resumed. Each stop names its claim as the release writes
// it, the role's own claim by no name (record.SuperviseRequest.ClaimOf).
func TestAReleaseResumesEachSuspendedClaimOfOneRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newIdleRig(t)
	agents := []claim.Agent{"sub-owner-f", "sub-owner-g"}
	subOwners := []*supervise.Machine{rig.subOwner(t, agents[0]), rig.subOwner(t, agents[1])}

	queued := rig.queuedBy(t, func() { rig.w.releaseIdlePod(ctx, rig.issue.Key) })
	if want := []string{"issue_bundle", "supervise:release", "supervise:release", "supervise:release", "issue_release"}; !slices.Equal(queued, want) {
		t.Fatalf("queued rows = %v, want the save, one stop for each live claim and the teardown", queued)
	}
	wantClaims := []string{string(rig.token), string(subOwners[0].Claim().Token), string(subOwners[1].Claim().Token)}
	slices.Sort(wantClaims)
	var gotStops []string
	for _, stop := range outboxClaimRequests(t, rig.pool, rig.issue.Key, "release") {
		token, err := stop.ClaimOf("legion", rig.issue.Key)
		if err != nil {
			t.Fatalf("the claim of the release's stop %+v: %v", stop, err)
		}
		gotStops = append(gotStops, string(token))
	}
	slices.Sort(gotStops)
	if !slices.Equal(gotStops, wantClaims) {
		t.Fatalf("the release's stops name %v, want %v: one for each live claim, by its token", gotStops, wantClaims)
	}

	// The release's five rows run one at a time on the issue's lifecycle lane.
	rig.drain(t)
	rig.drain(t)

	for _, machine := range append([]*supervise.Machine{rig.machine}, subOwners...) {
		if got := machine.Claim(); !got.Released() {
			t.Fatalf("the claim %s after the release = %s by %s, want it released", got.Token, got.State, got.SuspendedBy)
		}
	}
	records := rig.records(t)
	if len(records.Releases) != 1 {
		t.Fatalf("releases recorded = %+v, want the one", records.Releases)
	}
	if got := records.Releases[0]; !slices.Equal(got.Claims, wantClaims) || !slices.Equal(got.Roles, []string{"implementer", "sub-owner"}) {
		t.Fatalf("the release recorded claims %v and roles %v, want claims %v and each role once", got.Claims, got.Roles, wantClaims)
	}

	resumes := len(rig.rt.CallsOf("Resume"))
	for _, machine := range subOwners {
		token := machine.Claim().Token
		taken, err := rig.st.TakePodWake(ctx, "legion", rig.issue.Key, token, claim.RoleSubOwner, pods.WakeRoleMessage, time.Now().UTC(), 0)
		if err != nil || !taken {
			t.Fatalf("take the role message's wake of %s = %t, %v; want it taken: each claim of the role takes a wake of its own", token, taken, err)
		}
		enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree,
			Role: claim.RoleSubOwner, Claim: token, Generation: 1, Task: workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByRelease),
			WakeKind: pods.WakeRoleMessage, WakeDetail: string(token)}, time.Now().UTC()))
	}

	rig.drain(t)

	resumed := rig.rt.CallsOf("Resume")[resumes:]
	for i, machine := range subOwners {
		got := machine.Claim()
		if got.Released() {
			t.Errorf("the claim %s after its wake = %s by %s, want it resumed", got.Token, got.State, got.SuspendedBy)
		}
		session, file := "ses-"+string(agents[i]), "/tmp/"+string(agents[i])+".jsonl"
		of := slices.IndexFunc(resumed, func(call fake.Call) bool { return call.Spec.Claim == got.Token })
		if of < 0 {
			t.Errorf("no resume of %s among the runtime's resumes after the wakes, want one in its own session", got.Token)
			continue
		}
		if spec := resumed[of].Spec; spec.ResumeSessionFile != file || spec.ResumeSessionID != session {
			t.Errorf("the resume of %s continues the session %q of file %q, want its own, %q of file %q",
				got.Token, spec.ResumeSessionID, spec.ResumeSessionFile, session, file)
		}
	}
}
