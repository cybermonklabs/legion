package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Dispatch takes the role of each session of an issue from the set of role holders the daemon
// sends it (publishRoleHolders, record.Postgres.RoleHolders), so a re-role must reach that set. A
// key's claim the idle release suspended keeps its session as the holder of its role
// (supervise.HoldsRole) through the re-role and through the resume over that session, so no change
// of holder queues the set; the claim write that changes the role queues it (store's
// heldRoleMoves). So the start of the tester's step of key a's agent, `…-implementer`, released
// with its session ses-a, gives the claim the tester's role and resumes it, and the set Dispatch is
// sent next names ses-a as the tester, on the claim that works the tester's step. Before the start
// the set names ses-a as the implementer. With the role's write queueing nothing, the start leaves
// no publication queued, and Dispatch keeps ses-a as the implementer.
func TestAReroleOfAReleasedClaimReachesDispatchInItsNewRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, rt, pool := reroleRunner(t, phase.Testing, "testing")
	const issueKey = "LEGION-208"
	keyed := mustClaimToken(t, issueKey, claim.RoleImplementer)
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
	putPhaseRow(t, pool, runner.records, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
	// The store of a daemon with a workflow, whose claim writes queue the role-holder publication
	// (store.PublishRoleHolders).
	st := runner.trees.(*store.Store)
	st.PublishRoleHolders(nil)
	sup.deps.Store, sup.store = st, st
	machine := suspendedKeyedClaim(t, sup, keyed, claim.RoleImplementer, "ses-a", "/tmp/a.jsonl", supervise.SuspendedByReleased, "the issue's pod is released")

	client := &roleHoldersDispatch{}
	lane := &outbox{pool: pool, records: runner.records, dispatch: client, dispatchProject: gatePublishProject, now: time.Now, log: quietLogger()}
	published := func() []roleHoldersPublished {
		t.Helper()
		if drained, _ := lane.drain(ctx, "", []record.OutboxKind{record.OutboxKindRoleHoldersPublish}); !drained {
			t.Fatal("the role-holders lane did not drain")
		}
		return client.taken()
	}
	holds := func(role claim.Role) []roleHoldersPublished {
		return []roleHoldersPublished{{Issue: issueKey, Holders: []dispatch.RoleHolder{{Role: string(role), Session: "ses-a", Claim: string(keyed), WorksStep: true}}}}
	}
	if got, want := published(), holds(claim.RoleImplementer); !reflect.DeepEqual(got, want) {
		t.Fatalf("control: before the start Dispatch was sent %+v, want %+v", got, want)
	}

	resumes := len(rt.CallsOf("Resume"))
	start := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleTester, Claim: keyed,
		Phase: phase.Testing, Entry: 2, Task: "Test it.", Generation: 1}, time.Now())
	start.ID = 71
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("the tester's start: %v", err)
	}
	if calls := rt.CallsOf("Resume")[resumes:]; machine.Claim().Role != claim.RoleTester || len(calls) != 1 || calls[0].Spec.ResumeSessionID != "ses-a" {
		t.Fatalf("after the start the claim holds %s and was relaunched as %+v, want the tester, resumed once on ses-a: the case's premise",
			machine.Claim().Role, calls)
	}
	if got, want := published(), holds(claim.RoleTester); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the re-role Dispatch was sent %+v, want %+v: ses-a holds the tester's role now", got, want)
	}
}
