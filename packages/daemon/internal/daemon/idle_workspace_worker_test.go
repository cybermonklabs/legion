package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A workspace check reads through the claim whose open stored run works an open step, where that
// claim is live, and through the first live claim otherwise. Here key a's agent, implementer,
// works the tester's step beside the tester's own claim, which works no step. The check
// names the claim's role, and names the claim itself only where it is not that role's own token
// (record.IssueWorkspaceCheck.Claim): key a's claim holding the implementer's role is that role's
// own token and is named by its role alone, and key a's claim holding the tester's role is named
// beside it, where the tester's role alone would reach the tester's own claim. Where key a's claim
// is not live, the check falls back to the architect's own claim, the first live role's.
func TestAWorkspaceCheckFallsBackOnlyWhenItsWorkerIsNotLive(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	keyed := mustClaimToken(t, issue, claim.RoleImplementer)
	view := pods.IdleView{Project: "legion", Issue: issue, Tree: issue, Generation: 1,
		StepStanding: pods.StepStanding{Phase: phase.Testing, Planned: true,
			Running: []pods.RunningRow{{Task: "keyed-task", Kind: "step", Position: 1, Role: "tester", Agent: "implementer"}}}}
	view.Root.Generation = 1
	for _, writer := range []struct {
		name  string
		write func(pods.IdleView, workflow.IdleDecision, time.Time) (store.IdleReleaseMark, error)
	}{
		{"release", idleReleaseRows},
		{"close", leftPodCloseRows},
	} {
		for _, test := range []struct {
			name string
			// role is the role key a's claim holds, "" where it is not live.
			role claim.Role
			// wantRole and wantNamed are the check's role and the claim it names, and want the claim
			// those read back as (record.ClaimOrOwn).
			wantRole  claim.Role
			wantNamed claim.Token
			want      claim.Token
		}{
			{"worker-live", claim.RoleImplementer, claim.RoleImplementer, "", keyed},
			{"worker-live-at-the-steps-role", claim.RoleTester, claim.RoleTester, keyed, keyed},
			{"worker-not-live", "", claim.RoleArchitect, "", mustClaimToken(t, issue, claim.RoleArchitect)},
		} {
			t.Run(writer.name+"/"+test.name, func(t *testing.T) {
				t.Parallel()
				view := view
				view.Claims = []pods.IdleClaim{
					{Token: mustClaimToken(t, issue, claim.RoleArchitect), Role: claim.RoleArchitect, State: supervise.StateIdle},
					{Token: mustClaimToken(t, issue, claim.RoleTester), Role: claim.RoleTester, State: supervise.StateIdle},
				}
				if test.role != "" {
					view.Claims = append(view.Claims, pods.IdleClaim{Token: keyed, Role: test.role, State: supervise.StateIdle,
						WorkTask: "keyed-task", WorkRole: claim.RoleTester, WorkPhase: phase.Testing})
				}
				var live []store.ReleasedClaim
				for _, c := range view.Claims {
					live = append(live, store.ReleasedClaim{Token: c.Token, Role: c.Role})
				}
				mark, err := writer.write(view, workflow.IdleDecision{Claims: live}, time.Now().UTC())
				if err != nil || len(mark.Rows) == 0 {
					t.Fatalf("workspace rows = %+v, %v", mark, err)
				}
				var check record.IssueWorkspaceCheck
				if err := json.Unmarshal(mark.Rows[0].Payload, &check); err != nil {
					t.Fatal(err)
				}
				if check.Role != test.wantRole || check.Claim != test.wantNamed {
					t.Fatalf("workspace check names the role %s and the claim %q, want %s and %q", check.Role, check.Claim, test.wantRole, test.wantNamed)
				}
				if got, err := record.ClaimOrOwn("legion", issue, check.Role, check.Claim); err != nil || got != test.want {
					t.Fatalf("workspace check reads through %s (%v), want %s", got, err, test.want)
				}
			})
		}
	}
}

// A declined workspace check tells the claim the check read through that the release waits for
// its push (roleDecline): here the implementer's stored run names key a's agent, tester,
// live on the implementer's step, beside the implementer's own claim, which works no step. The
// release's check names key a's claim (checkClaim), so its read and its decline's message go to
// key a's claim, and the implementer's own claim is told nothing.
func TestAStepWorkspaceDeclineReachesItsWorkerBesideAnOlderRoleClaim(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	worker := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	locator, err := rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: worker, Role: claim.RoleImplementer})
	if err != nil {
		t.Fatalf("mint key a's locator: %v", err)
	}
	stored := supervise.Claim{Token: worker, Project: "legion", Tree: rig.issue.Tree, Issue: rig.issue.Key,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle,
		Locator: &locator, Session: "ses-a", SessionFile: "/tmp/a.jsonl", PluginContract: api.DaemonAPIVersion()}
	if err := rig.st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("seed key a's claim: %v", err)
	}
	if _, err := rig.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore key a's claim: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now() - interval '25 minutes', activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where token = $1`, string(worker)); err != nil {
		t.Fatalf("backdate key a's claim: %v", err)
	}
	notices := &outboxPublisher{}
	rig.runner.notices = notices
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
	marked, err := rig.st.ReleaseIdleIssue(ctx, "legion", rig.issue.Key, record.OutOfWorkflowStatuses, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		view.StepStanding = pods.StepStanding{Phase: phase.Implementing, Planned: true,
			Running: []pods.RunningRow{{Task: "keyed-task", Kind: "step", Position: 1, Role: "implementer", Agent: "tester"}}}
		for i := range view.Claims {
			if view.Claims[i].Token == worker {
				view.Claims[i].WorkTask, view.Claims[i].WorkRole, view.Claims[i].WorkPhase = "keyed-task", claim.RoleImplementer, phase.Implementing
			}
		}
		return idleReleaseRows(view, workflow.IdleDecision{Release: true, Claims: []store.ReleasedClaim{
			{Token: rig.token, Role: claim.RoleImplementer},
			{Token: worker, Role: claim.RoleImplementer},
		}}, time.Now().UTC())
	}, nil)
	if err != nil || !marked {
		t.Fatalf("mark the two-claim release = %t, %v", marked, err)
	}
	rig.drain(t)
	if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 || reads[0].Token != worker {
		t.Fatalf("the workspace was read %+v, want one read through key a's claim %s", reads, worker)
	}
	if got := roleMessages(notices, string(worker)); len(got) != 1 {
		t.Fatalf("workspace decline delivered %d messages to step worker %s, want one; all topics: %v", len(got), worker, notices.topics())
	}
	if got := roleMessages(notices, string(rig.token)); len(got) != 0 {
		t.Fatalf("workspace decline reached older role claim %s: %v", rig.token, got)
	}
}

// Each claim's work facts are read from its own stored run. A live worker of task b is selected
// when a is held, or when a is open but its worker is not live; neither case falls back to the
// architect or borrows task a's worker.
func TestCheckClaimReadsTheTasksStepsAgent(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	implA, err := claim.AgentToken("legion", issue, "impl-a")
	if err != nil {
		t.Fatal(err)
	}
	implB, err := claim.AgentToken("legion", issue, "impl-b")
	if err != nil {
		t.Fatal(err)
	}
	arch := mustClaimToken(t, issue, claim.RoleArchitect)

	for _, tc := range []struct {
		name   string
		aHeld  bool
		aState supervise.ClaimState
	}{
		{name: "task a is held and both agents are live", aHeld: true, aState: supervise.StateIdle},
		{name: "both tasks are open and only task b's agent is live", aHeld: false, aState: supervise.StateSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view := pods.IdleView{
				Project: "legion", Issue: issue, Tree: issue, Generation: 1,
				StepStanding: pods.StepStanding{
					Phase:   phase.Implementing,
					Planned: true,
					Running: []pods.RunningRow{
						{Task: "a", Held: tc.aHeld, Kind: "step", Position: 1, Role: string(claim.RoleImplementer), Agent: "impl-a", At: 1},
						{Task: "b", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), Agent: "impl-b", At: 1},
					},
				},
				Claims: []pods.IdleClaim{
					{Token: arch, Role: claim.RoleArchitect, State: supervise.StateIdle},
					{Token: implA, Role: claim.RoleImplementer, State: tc.aState, WorkTask: "a", WorkRole: claim.RoleImplementer, WorkPhase: phase.Implementing},
					{Token: implB, Role: claim.RoleImplementer, State: supervise.StateIdle, WorkTask: "b", WorkRole: claim.RoleImplementer, WorkPhase: phase.Implementing},
				},
			}
			var live []store.ReleasedClaim
			for _, c := range view.Claims {
				if c.Live() {
					live = append(live, store.ReleasedClaim{Token: c.Token, Role: c.Role})
				}
			}
			got := checkClaim(view, live)
			if got.Token != implB {
				t.Fatalf("checkClaim = %+v, want task b's agent %s", got, implB)
			}
		})
	}
}
