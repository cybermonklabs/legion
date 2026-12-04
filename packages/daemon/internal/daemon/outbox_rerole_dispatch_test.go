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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	keyed := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
	putPhaseRow(t, pool, records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	// The store of a daemon with a workflow, whose claim writes queue the role-holder publication
	// (store.PublishRoleHolders).
	st := outboxTreeStore(t, pool, issue.Tree)
	st.PublishRoleHolders(nil)
	sup.deps.Store, sup.store = st, st
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the claim of key a: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: keyed, Exempt: true}); err != nil {
		t.Fatalf("spawn key a's agent: %v", err)
	}
	launch := machine.Claim().Generation
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: keyed, Generation: launch, Session: "ses-a", SessionFile: "/tmp/a.jsonl"}); err != nil {
		t.Fatalf("register key a's agent: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: keyed, Generation: launch, Session: "ses-a"}); err != nil {
		t.Fatalf("ready key a's agent: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: keyed, Reason: "the issue's pod is released", By: supervise.SuspendedByReleased}); err != nil {
		t.Fatalf("release key a's agent: %v", err)
	}

	client := &roleHoldersDispatch{}
	lane := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: gatePublishProject, now: time.Now, log: quietLogger()}
	published := func() []roleHoldersPublished {
		t.Helper()
		if drained, _ := lane.drain(ctx, "", []record.OutboxKind{record.OutboxKindRoleHoldersPublish}); !drained {
			t.Fatal("the role-holders lane did not drain")
		}
		return client.taken()
	}
	holds := func(role claim.Role) []roleHoldersPublished {
		return []roleHoldersPublished{{Issue: issue.Key, Holders: []dispatch.RoleHolder{{Role: string(role), Session: "ses-a", Claim: string(keyed), WorksStep: true}}}}
	}
	if got, want := published(), holds(claim.RoleImplementer); !reflect.DeepEqual(got, want) {
		t.Fatalf("control: before the start Dispatch was sent %+v, want %+v", got, want)
	}

	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
		trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		},
	}
	resumes := len(rt.CallsOf("Resume"))
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Claim: keyed,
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
