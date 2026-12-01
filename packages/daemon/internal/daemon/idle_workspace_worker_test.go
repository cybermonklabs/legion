package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A workspace check reads through the role of the claim that works the issue's open step, where
// that claim is live (checkClaim, record.WorkerClaim over the view's phases rows), and through the
// first live role otherwise. Here the tester's phases row names the agent of key a, `…-implementer`,
// on the tester's step, beside the tester's own claim, `…-tester`, which works no step. Where key
// a's claim is live, the check names its role, the implementer, whose worker the executor tells
// (workerToken); read by the step's role, it would name the tester and tell the tester's own claim
// at the decline. Where key a's claim is live holding the tester's role, the check names the tester.
// Where it is not live, the check falls back to the first live role, the architect.
func TestAWorkspaceCheckFallsBackOnlyWhenItsWorkerIsNotLive(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	keyed := mustClaimToken(t, issue, claim.RoleImplementer)
	view := pods.IdleView{Project: "legion", Issue: issue, Tree: issue, Generation: 1,
		StepStanding: pods.StepStanding{Phase: phase.Testing},
		Phases:       map[claim.Role]pods.IdlePhase{claim.RoleTester: {Claim: keyed, StepTask: "keyed-task"}}}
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
			want claim.Role
		}{
			{"worker-live", claim.RoleImplementer, claim.RoleImplementer},
			{"worker-live-at-the-steps-role", claim.RoleTester, claim.RoleTester},
			{"worker-not-live", "", claim.RoleArchitect},
		} {
			t.Run(writer.name+"/"+test.name, func(t *testing.T) {
				t.Parallel()
				view := view
				view.Claims = []pods.IdleClaim{
					{Token: mustClaimToken(t, issue, claim.RoleArchitect), Role: claim.RoleArchitect, State: supervise.StateIdle},
					{Token: mustClaimToken(t, issue, claim.RoleTester), Role: claim.RoleTester, State: supervise.StateIdle},
				}
				if test.role != "" {
					view.Claims = append(view.Claims, pods.IdleClaim{Token: keyed, Role: test.role, State: supervise.StateIdle})
				}
				var live []claim.Role
				for _, c := range view.Claims {
					live = append(live, c.Role)
				}
				mark, err := writer.write(view, workflow.IdleDecision{Roles: live}, time.Now().UTC())
				if err != nil || len(mark.Rows) == 0 {
					t.Fatalf("workspace rows = %+v, %v", mark, err)
				}
				var check struct {
					Role claim.Role `json:"role"`
				}
				if err := json.Unmarshal(mark.Rows[0].Payload, &check); err != nil {
					t.Fatal(err)
				}
				if check.Role != test.want {
					t.Fatalf("workspace check reads through %s, want %s", check.Role, test.want)
				}
			})
		}
	}
}

// A declined workspace check tells the claim of the worker on the role's step that the release
// waits for its push (roleDecline, workerToken): here the implementer's phases row names the agent
// of key a, `…-tester`, on the implementer's step, beside the implementer's own claim, which works
// no step. The decline's message goes to key a's claim; read by the role's own token, it would
// tell the implementer's own claim.
func TestAStepWorkspaceDeclineReachesItsWorkerBesideAnOlderRoleClaim(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	worker := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: rig.issue.Key, Role: claim.RoleImplementer, Claim: worker,
			StepTask: "keyed-task", StepPlace: 1, Entry: 1})
	}); err != nil {
		t.Fatalf("name key a's claim on the implementer's step: %v", err)
	}
	work := runtime.WorkspaceWork{Head: "unchanged-head", Count: 1}
	decline, _, _, err := rig.runner.declineFor(ctx, rig.issue.Key, record.IssueWorkspaceCheck{Role: claim.RoleImplementer}, time.Now().UTC(), work, nil)
	if err != nil {
		t.Fatalf("decline the release: %v", err)
	}
	if decline.Message == nil {
		t.Fatal("the decline carries no message, want one to the step's worker")
	}
	var message record.RoleMessage
	if err := json.Unmarshal(decline.Message.Payload, &message); err != nil {
		t.Fatalf("decode the decline's message: %v", err)
	}
	if message.Role != string(worker) {
		t.Fatalf("the decline tells %s, want the worker on the implementer's step, %s, not the role's own claim %s", message.Role, worker, rig.token)
	}
}
