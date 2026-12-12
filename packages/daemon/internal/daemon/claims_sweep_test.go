package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The minute sweep's list (sweepClaims) holds, beside the project's live claims, an entry for each
// machine the supervisor holds whose claim the live read does not, so a claim retired at the read
// and retried while the sweep's reconciliation runs is refreshed by that same sweep, as main's
// read of every claim made it: the retired claim's entry is in the list, and the plugin refresh
// judges the token by its machine as it stands when it runs (refreshStalePlugins), now registered
// on a stale contract, and posts its StalePlugin, which relaunches it. The claim is the project
// controller's, which the lane relaunches where it finds it (supervise.RelaunchesWithoutATask): an
// idle worker would wait for its next task. A refresh handed the live claims alone posts nothing
// for it. The list's read is one read of the project's live claims, which returns no row of the
// fixture's retired history, poisoned.
func TestAClaimRetriedDuringTheSweepIsRefreshedInThatSweep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	seedHistory(t, pool, true)
	// The claim's agent registers on contract 24, below the daemon's own: a claim the plugin
	// refresh relaunches (staleForTheLane). The machine's registration path is told it can
	// relaunch onto no plugin, so that registration stands where it lands rather than relaunching
	// the claim at once (staleRegistration), and the StalePlugin the sweep's refresh posts is what
	// relaunches it (refreshPlugin).
	sup, rt := newPluginSupervisor(t, api.DaemonAPIVersion(), false)
	trace := &claimsTrace{}
	sup.store = tracedStore(t, pool.Config().ConnString(), trace)
	token := claim.ControllerToken("legion")
	retired := supervise.Claim{Token: token, Project: "legion", Role: claim.RoleController,
		Generation: 1, State: supervise.StateRetired, Session: "ses-controller", SessionFile: "/sessions/controller.jsonl", PluginContract: 1}
	if err := sup.store.PutClaim(ctx, retired); err != nil {
		t.Fatalf("store the retired claim: %v", err)
	}
	if _, err := sup.restore(ctx, []supervise.Claim{retired}); err != nil {
		t.Fatalf("restore the retired claim: %v", err)
	}
	s := &supervision{log: quietLogger(), supervisor: sup, plan: plan{pluginRelaunchable: true}}

	mark := trace.mark()
	claims, err := s.sweepClaims(ctx)
	if err != nil {
		t.Fatalf("the sweep's read: %v", err)
	}
	reads := claimsReads(t, trace.since(mark))
	if len(reads) != 1 || !reads[0].is("internal/store Store.LiveClaimsTx 1") {
		t.Errorf("the sweep read %v, want one read of the project's live claims", reads)
	}
	at := slices.IndexFunc(claims, func(c supervise.Claim) bool { return c.Token == token })
	if at < 0 || claims[at].State != supervise.StateRetired || claims[at].Issue != retired.Issue {
		t.Fatalf("the sweep's list %v holds no entry of the retired claim's machine", claims)
	}

	// The retry the operator makes while the sweep's reconciliation runs: the claim's machine
	// launches it again, and its agent registers on a stale contract.
	machine, _ := sup.Machine(token)
	if err := machine.Handle(ctx, supervise.RequestRetry{Claim: token}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	machine.Wait()
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: machine.Claim().Generation,
		Session: retired.Session, SessionFile: retired.SessionFile, CapabilityHash: []byte("208"), PluginContract: 24}); err != nil {
		t.Fatalf("register: %v", err)
	}
	machine.Wait()
	resumed := len(resumesOf(rt, token))
	// decided returns once the claim's machine has decided every event posted to it before.
	decided := func(what string) {
		done := make(chan struct{})
		sup.drained(token, done)
		testwait.Receive(t, what, done)
	}

	live := slices.DeleteFunc(slices.Clone(claims), func(c supervise.Claim) bool { return c.Token == token })
	s.refreshStalePlugins(live, "sweep")
	decided("the claim's machine to decide what a refresh handed the live claims alone posted it")
	if got := len(resumesOf(rt, token)); got != resumed {
		t.Errorf("a refresh handed the live claims alone relaunched the retried claim (%d resumes, want %d): this case proves nothing", got, resumed)
	}
	s.refreshStalePlugins(claims, "sweep")
	decided("the claim's machine to decide what the sweep's refresh posted it")
	testwait.Eventually(t, "the sweep's refresh to relaunch the claim retried during its reconciliation", func() bool {
		return len(resumesOf(rt, token)) == resumed+1
	})
}

// After a restart, a start row of a retired role retries its claim through the machine the boot's
// read restored (outbox.go's start of a claim it supervises), resuming the claim's kept session,
// not a fresh admission: over the fixture's history of 10,000 retired claims of other issues and
// trees, the store the restart reads with traces each statement, and from the end of the restore
// to the retry no statement reads every claim of the project and every statement of claims is a
// line of the inventory.
func TestAStartOfARetiredRoleAfterARestartRetriesItsClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	openTree(t, pool, "LEGION", issue.Tree)
	holdSlot(t, pool, issue.Key)
	seedHistory(t, pool, false)
	st := outboxTreeStore(t, pool)
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateRetired, Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"}); err != nil {
		t.Fatalf("store the retired implementer: %v", err)
	}

	// The restart: a new supervisor restores the issue's claims as the store holds them, the part
	// of the boot's read of every claim of the project that the start row reaches.
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	stored, err := st.IssueClaims(ctx, "legion", issue.Key)
	if err != nil {
		t.Fatalf("the boot's read: %v", err)
	}
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore: %v", err)
	}
	restored, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("the restore made no machine of %s", token)
	}
	trace := &claimsTrace{}
	traced := tracedStore(t, pool.Config().ConnString(), trace)
	sup.store = traced
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: traced,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		},
		remove: func(context.Context, workspace.Workspace, sync.Locker) error { return nil },
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: claim.RoleImplementer, Generation: issue.Generation, Phase: issue.Phase, Task: "Implement it.", NeedsSlot: true}, time.Now()))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start row: %v", err)
	}
	restored.Wait()
	if machine, _ := sup.Machine(token); machine != restored {
		t.Errorf("the start made a machine of its own for %s, want the one the boot's read restored", token)
	}
	if got := restored.Claim(); got.State == supervise.StateRetired || got.Session != "ses-implementer" {
		t.Errorf("the implementer after the start is %s on session %q, want it retried on its kept session", got.State, got.Session)
	}
	if resumed := resumesOf(rt, token); len(resumed) != 1 {
		t.Errorf("the start resumed the kept session %d times, want once", len(resumed))
	}
	if every := projectReads(claimsReads(t, trace.since(0))); len(every) != 0 {
		t.Errorf("the start read every claim of the project: %v", every)
	}
}
