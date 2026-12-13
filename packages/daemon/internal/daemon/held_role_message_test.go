package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func sessionKeptClaim(t *testing.T, sup *supervisor, role claim.Role, state supervise.ClaimState) *supervise.Machine {
	t.Helper()
	return sessionKeptClaimAt(t, sup, role, state, 1, "ses-"+string(role))
}
func sessionKeptClaimAt(t *testing.T, sup *supervisor, role claim.Role, state supervise.ClaimState, generation uint64, session string) *supervise.Machine {
	t.Helper()
	token := mustClaimToken(t, "LEGION-208", role)
	c := supervise.Claim{Token:token, Project:"legion", Tree:"LEGION-208", Issue:"LEGION-208", Role:role,
		Generation:generation, ServingGeneration:1, State:state, Session:session, SessionFile:t.TempDir()+"/session.jsonl", Locator:pluginTestLocator(token)}
	if err := sup.deps.Store.PutClaim(context.Background(), c); err != nil { t.Fatal(err) }
	if _, err := sup.restore(context.Background(), []supervise.Claim{c}); err != nil { t.Fatal(err) }
	m, ok := sup.Machine(token); if !ok { t.Fatal("restored claim has no machine") }; return m
}
func moveHookIssuePhase(t *testing.T, pool *store.Pool, records record.Store, to phase.Phase) {
	t.Helper()
	putOutboxIssue(t, pool, records, record.Issue{Key:"LEGION-208", Repo:"acme/widgets", DefaultBranch:"main", GitHubRepo:"acme/widgets", Project:"LEGION", Tree:"LEGION-208", Title:"Workflow", Phase:to, Generation:1, Status:"in_progress", Rank:"U", LastDispatchSeq:6})
}
func dueNow(t *testing.T, pool *store.Pool) { t.Helper(); if _, err := pool.Exec(context.Background(), "update outbox set next_at=now()-interval '1 second'"); err != nil { t.Fatal(err) } }
func drain(t *testing.T, r *outbox) { t.Helper(); if err := r.RunOnce(context.Background()); err != nil { t.Fatal(err) } }
func storedRows(t *testing.T) map[string]record.OutboxPayload {
	t.Helper(); token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	return map[string]record.OutboxPayload{"role-message": record.RoleMessage{Role:string(token), Body:"The head's checks passed."}, "hook-prompt":firedHook}
}

func TestHeldRoleMessagesFollowTheirSessionAndStep(t *testing.T) {
	t.Parallel()
	for name, payload := range storedRows(t) {
		for _, state := range []supervise.ClaimState{supervise.StateReady, supervise.StateIdle, supervise.StateWorking, supervise.StateLaunching, supervise.StateShimConnected, supervise.StateRegistered, supervise.StateLaunchUncertain, supervise.StateQueued} {
			t.Run(name+"/retained-state/"+string(state), func(t *testing.T) {
				p := &holderPublisher{keeps:true}; r, sup, pool := hookRunner(t, p)
				m := sessionKeptClaim(t, sup, claim.RoleImplementer, state); topic := notify.RoleTopicPrefix+string(m.View().Token); p.setAbsent(topic)
				enqueueOutbox(t, pool, r.records, mustOutboxRow(t, "LEGION-208", payload, time.Now().Add(-time.Minute)))
				drain(t, r); if rowsOf(t, pool, payload.OutboxKind()) != 1 { t.Fatal("no-holder row was dropped") }
				r.now = func() time.Time { return time.Now().Add(2*time.Hour) }; dueNow(t, pool); drain(t, r)
				if rowsOf(t, pool, payload.OutboxKind()) != 1 || len(p.keptCopies()) != 0 { t.Fatal("session hold expired or acquired a second keeper") }
				p.setAbsent(); dueNow(t, pool); drain(t, r)
				if _, delivered := p.snapshot(); len(delivered) != 1 || delivered[0].keep || rowsOf(t, pool, payload.OutboxKind()) != 0 { t.Fatalf("holding-again delivered %+v", delivered) }
			})
		}
		for _, event := range []string{"fresh-session", "phase-moved", "claim-failed", "claim-retired", "restart", "issue-unreadable", "implementation-phases", "independent-rows"} {
			t.Run(name+"/"+event, func(t *testing.T) {
				p := &holderPublisher{}; r, sup, pool := hookRunner(t, p); m := sessionKeptClaim(t, sup, claim.RoleImplementer, supervise.StateIdle)
				p.setAbsent(notify.RoleTopicPrefix+string(m.View().Token)); enqueueOutbox(t, pool, r.records, mustOutboxRow(t, "LEGION-208", payload, time.Now().Add(-time.Minute))); drain(t, r)
				if rowsOf(t, pool, payload.OutboxKind()) != 1 { t.Fatal("row was not held") }
				wantRows, wantDelivered := 0, 0
				switch event {
				case "fresh-session": fresh, _ := newOutboxSupervisor(t, "legion", t.TempDir()); sessionKeptClaimAt(t, fresh, claim.RoleImplementer, supervise.StateIdle, 2, "fresh-session"); r.supervisor = fresh; p.setAbsent()
				case "phase-moved": moveHookIssuePhase(t, pool, r.records, phase.Testing); p.setAbsent()
				case "claim-failed", "claim-retired":
					fresh, _ := newOutboxSupervisor(t, "legion", t.TempDir()); state := supervise.StateFailed; if event == "claim-retired" { state = supervise.StateRetired }; sessionKeptClaim(t, fresh, claim.RoleImplementer, state); r.supervisor = fresh; p.setAbsent()
				case "restart": fresh, _ := newOutboxSupervisor(t, "legion", t.TempDir()); sessionKeptClaimAt(t, fresh, claim.RoleImplementer, supervise.StateIdle, 2, m.View().Session); r.supervisor = fresh; p.setAbsent(); wantDelivered = 1
				case "issue-unreadable":
					reads := &issueReadsFailing{Store:r.records}; reads.armed.Store(true); r.records = reads; p.setAbsent(); dueNow(t, pool); drain(t, r)
					if rowsOf(t, pool, payload.OutboxKind()) != 1 || reads.armed.Load() { t.Fatal("failed issue read did not retry") }; wantDelivered = 1
				case "implementation-phases": moveHookIssuePhase(t, pool, r.records, phase.Retro); wantRows = 1
				case "independent-rows":
					tester := sessionKeptClaim(t, sup, claim.RoleTester, supervise.StateIdle)
					enqueueOutbox(t, pool, r.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role:string(tester.View().Token), Body:"Independent later message."}, time.Now().Add(-time.Second))); wantRows, wantDelivered = 1, 1
				}
				dueNow(t, pool); drain(t, r)
				if left := rowsOf(t, pool, payload.OutboxKind()); left != wantRows { t.Fatalf("rows %d, want %d", left, wantRows) }
				if _, delivered := p.snapshot(); len(delivered) != wantDelivered { t.Fatalf("delivered %+v, want %d", delivered, wantDelivered) }
			})
		}
	}
}

type issueReadsFailing struct { record.Store; armed atomic.Bool }
func (s *issueReadsFailing) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if s.armed.CompareAndSwap(true, false) { return nil, errors.New("issue read failed") }; return s.Store.Issue(ctx, tx, key)
}

func TestAHeldArchitectMessageKeepsItsWorkAcrossPhases(t *testing.T) {
	t.Parallel()
	p := &holderPublisher{}; r, sup, pool := hookRunner(t, p); m := sessionKeptClaim(t, sup, claim.RoleArchitect, supervise.StateIdle)
	p.setAbsent(notify.RoleTopicPrefix+string(m.View().Token)); enqueueOutbox(t, pool, r.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role:string(m.View().Token), Body:"Read the settled checks."}, time.Now().Add(-time.Minute)))
	drain(t, r); moveHookIssuePhase(t, pool, r.records, phase.Reviewing); dueNow(t, pool); drain(t, r)
	if rowsOf(t, pool, record.OutboxKindRoleMessage) != 1 { t.Fatal("architect hold ended at phase movement") }
}

func TestEveryRoleExecutorKeepsItsOwnNoHolderRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name string; payload record.OutboxPayload; session bool; pastHour bool; want int }{
		{"roleMessage", record.RoleMessage{Role:string(mustClaimToken(t,"LEGION-208",claim.RoleImplementer)),Body:"Checks passed."},true,true,1},
		{"hookPrompt", firedHook,true,true,1},
		{"phaseEnded", record.PhaseEnded{Role:claim.RoleImplementer,From:phase.Implementing,To:phase.Testing},true,true,0},
		{"capPrompt", record.CapPrompt{Role:claim.RoleImplementer,Claim:mustClaimToken(t,"LEGION-208",claim.RoleImplementer),Body:"Read the cap."},true,true,0},
		{"roleMessage-no-claim",record.RoleMessage{Role:string(mustClaimToken(t,"LEGION-208",claim.RoleImplementer)),Body:"Checks passed."},false,false,0},
	} {
		t.Run(row.name,func(t *testing.T) {
			p:= &holderPublisher{}; r,sup,pool:=hookRunner(t,p); token:=mustClaimToken(t,"LEGION-208",claim.RoleImplementer)
			if row.session { sessionKeptClaim(t,sup,claim.RoleImplementer,supervise.StateIdle) }; p.setAbsent(notify.RoleTopicPrefix+string(token))
			enqueueOutbox(t,pool,r.records,mustOutboxRow(t,"LEGION-208",row.payload,time.Now().Add(-time.Minute))); if row.pastHour { r.now=func()time.Time{return time.Now().Add(2*time.Hour)} }; drain(t,r)
			if got:=rowsOf(t,pool,row.payload.OutboxKind()); got!=row.want { t.Fatalf("%s rows %d, want %d",row.name,got,row.want) }
		})
	}
}
