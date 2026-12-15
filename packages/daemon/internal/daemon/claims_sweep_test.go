package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The minute sweep's list (sweepClaims) holds, beside the project's live claims, an entry for each
// machine the supervisor holds whose claim the live read does not, so a claim retired at the read
// and retried while the sweep's reconciliation runs is refreshed by that same sweep, as main's
// read of every claim made it: the retired claim's entry is in the list, and the plugin refresh
// judges the token by its machine as it stands when it runs (refreshStalePlugins), now registered
// on a stale contract, and posts its StalePlugin. A refresh handed the live claims alone posts
// nothing for it. The list's read is one read of the project's live claims, which returns no row
// of the fixture's retired history, poisoned.
func TestAClaimRetriedDuringTheSweepIsRefreshedInThatSweep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	seedHistory(t, pool, true)
	// The deployment ships the plugin of contract 24, below the daemon's own: a claim registered on
	// it is one the plugin refresh relaunches (staleForTheLane).
	sup, _ := newPluginSupervisor(t, 24, true)
	trace := &claimsTrace{}
	sup.store = tracedStore(t, pool.Config().ConnString(), trace)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	retired := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateRetired, Session: "ses-208", SessionFile: "/sessions/208.jsonl", PluginContract: 1}
	if err := sup.store.PutClaim(ctx, retired); err != nil {
		t.Fatalf("store the retired claim: %v", err)
	}
	if _, err := sup.restore(ctx, []supervise.Claim{retired}); err != nil {
		t.Fatalf("restore the retired claim: %v", err)
	}
	var mu sync.Mutex
	var admitted []claim.Token
	s := &supervision{log: quietLogger(), supervisor: sup, plan: plan{pluginRelaunchable: true}, refreshGate: supervise.NewRefreshGate(4),
		afterRefreshAdmit: func(token claim.Token, _ *supervise.RefreshCredit) {
			mu.Lock()
			defer mu.Unlock()
			admitted = append(admitted, token)
		}}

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

	live := slices.DeleteFunc(slices.Clone(claims), func(c supervise.Claim) bool { return c.Token == token })
	s.refreshStalePlugins(ctx, live, "sweep")
	mu.Lock()
	if len(admitted) != 0 {
		t.Errorf("a refresh handed the live claims alone admitted %v, want nothing: this case proves nothing", admitted)
	}
	mu.Unlock()
	s.refreshStalePlugins(ctx, claims, "sweep")
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(admitted, []claim.Token{token}) {
		t.Errorf("the sweep's refresh admitted %v, want the claim retried during its reconciliation, %s", admitted, token)
	}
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
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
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

func TestSubOwnerClaimsSurviveSupervisorRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	openTree(t, pool, "LEGION", issue.Tree)
	holdSlot(t, pool, issue.Key)
	st := outboxTreeStore(t, pool)

	type owner struct {
		agent   claim.Agent
		session string
	}
	owners := []owner{{"sub-owner", "ses-f"}, {"sub-owner-2", "ses-g"}}
	tokens := make([]claim.Token, 0, len(owners))
	for _, owner := range owners {
		token, err := claim.AgentToken("legion", issue.Key, owner.agent)
		if err != nil {
			t.Fatalf("derive %s: %v", owner.agent, err)
		}
		tokens = append(tokens, token)
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleSubOwner, Generation: 1, State: supervise.StateRetired,
			Session: owner.session, SessionFile: "/sessions/" + owner.session + ".jsonl"}); err != nil {
			t.Fatalf("store %s: %v", token, err)
		}
	}
	stored, err := st.IssueClaims(ctx, "legion", issue.Key)
	if err != nil {
		t.Fatalf("read claims at restart: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore claims: %v", err)
	}
	for i, token := range tokens {
		machine, ok := sup.Machine(token)
		if !ok {
			t.Errorf("restart lost %s", token)
			continue
		}
		got := machine.Claim()
		if got.Issue != issue.Key || got.Role != claim.RoleSubOwner || got.Generation != 1 || got.Session != owners[i].session {
			t.Errorf("restored %s = %+v; want its issue, role, generation and session", token, got)
		}
	}
}

func TestSubOwnerStartRefusesMalformedAndCrossIssueClaims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		token claim.Token
		valid bool
	}{
		{"own issue", "legion-legion-legion-208-sub-owner-2", true},
		{"malformed", "not-a-claim-token", false},
		{"another issue", "legion-legion-legion-209-sub-owner-2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := record.NewOutboxRow("LEGION-208", record.SuperviseRequest{
				Op: "start", Tree: "LEGION-208", Role: claim.RoleSubOwner, Claim: tc.token,
				Task: "Manage the parts.", PlanTask: "f", Generation: 1, OwnerRunID: "owner-run",
			}, time.Now())
			if (err == nil) != tc.valid {
				t.Errorf("start with claim %q: %v; want valid=%t", tc.token, err, tc.valid)
			}
		})
	}
}
