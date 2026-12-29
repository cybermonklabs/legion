package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

func TestAQueuedClaimOfAnIssueInTheWorkflowKeepsItsMachine(t *testing.T) {
	t.Parallel()
	r := newOverRig(t, "LEGION-401", "LEGION-402", "LEGION-403")

	stopped := r.running("LEGION-401", claim.RoleImplementer)
	r.wantSupervised(stopped, "the launched implementer of LEGION-401, which no pin holds")
	r.stop(stopped)
	r.wantSupervised(stopped, "the implementer of LEGION-401 its operator's stop left queued")

	r.setStatus("LEGION-402", "backlog")
	parked := r.queued("LEGION-402", claim.RolePlanner)
	r.supervised(parked)
	r.wantSupervised(parked.Token, "the queued planner of LEGION-402, parked in backlog")

	over := putOverClaim(t, r.st, r.pool, r.queued("LEGION-403", claim.RoleTester))
	loadOverMachine(t, r.sup, over.Token)
	r.awaitEvicted(over.Token, "the machine of the over tester of LEGION-403 to leave the supervisor")

	for _, token := range []claim.Token{stopped, parked.Token} {
		if !r.sup.post(token, supervise.OverMoved{Claim: token}) {
			t.Fatalf("no machine of %s took the reread of its over mark", token)
		}
		r.settled(token)
		r.wantSupervised(token, "a queued claim of an issue not out of the workflow for good, after it reread its over mark")
		if stored := r.stored(token); stored.State != supervise.StateQueued || stored.Over || stored.Session == "" {
			t.Fatalf("%s is stored %s with over %t and session %q, want queued, not over, its session kept", token, stored.State, stored.Over, stored.Session)
		}
	}
	if got := r.sup.count(); got != 2 {
		t.Fatalf("the supervisor holds %d machines, want the two queued claims of issues not out of the workflow for good", got)
	}
}

func TestAnIssueLeavingTheWorkflowAfterItsClaimEndedEvictsTheClaimsMachine(t *testing.T) {
	t.Parallel()
	r := newOverRig(t, "LEGION-411", "LEGION-412")
	close(r.sup.restored)

	ended := r.queued("LEGION-411", claim.RoleImplementer)
	r.supervised(ended)
	parked := r.queued("LEGION-412", claim.RoleImplementer)
	r.supervised(parked)
	r.wantSupervised(ended.Token, "the queued implementer of LEGION-411, its issue in the workflow")
	r.wantSupervised(parked.Token, "the queued implementer of LEGION-412, its issue in the workflow")

	r.putStatus("LEGION-412", "backlog")
	if told := r.toldMoves(); len(told) != 0 {
		t.Fatalf("the write of LEGION-412 into backlog told the supervisor %+v, want nothing: backlog leaves the workflow for a while, not for good", told)
	}
	r.settled(parked.Token)
	r.wantSupervised(parked.Token, "the queued implementer of LEGION-412, parked in backlog")

	r.putStatus("LEGION-411", record.DoneStatus)
	if told := r.toldMoves(); !slices.Equal(told, []overMove{{issue: "LEGION-411", left: true}}) {
		t.Fatalf("the writes told the supervisor %+v, want LEGION-411 leaving the workflow for good, alone", told)
	}
	r.awaitEvicted(ended.Token, "the machine of the implementer of LEGION-411 to leave the supervisor once its issue is done")
	if stored := r.stored(ended.Token); !supervise.ClaimOver(&stored) || stored.Session != ended.Session {
		t.Fatalf("the implementer of LEGION-411 is stored %s with over %t and session %q, want it over with its session kept", stored.State, stored.Over, stored.Session)
	}
	r.settled(parked.Token)
	r.wantSupervised(parked.Token, "the queued implementer of LEGION-412 once LEGION-411 is done")
}

func TestAClaimEndedAfterItsIssueLeftTheWorkflowLeavesOnItsOwnWrite(t *testing.T) {
	t.Parallel()
	r := newOverRig(t, "LEGION-421")
	token := r.running("LEGION-421", claim.RoleImplementer)
	machine, _ := r.sup.Machine(token)

	r.setStatus("LEGION-421", record.DoneStatus)
	if stored := r.stored(token); stored.Over || stored.State == supervise.StateQueued {
		t.Fatalf("the running implementer of the done LEGION-421 is stored %s with over %t, want it running and not over", stored.State, stored.Over)
	}
	r.settled(token)
	r.wantSupervised(token, "the running implementer of LEGION-421 once its issue is done")

	r.stop(token)
	r.awaitEvicted(token, "the machine of the implementer of LEGION-421 to leave the supervisor once its stop left it over")
	if got := machine.Claim(); !supervise.ClaimOver(&got) || got.Session == "" {
		t.Fatalf("the evicted machine holds %s with over %t and session %q, want the stop's write to have told it over, its session kept",
			got.State, got.Over, got.Session)
	}
	if stored := r.stored(token); !supervise.ClaimOver(&stored) {
		t.Fatalf("the implementer of LEGION-421 is stored %s with over %t, want it over", stored.State, stored.Over)
	}
}

func TestAnIssueThatComesBackSupervisesItsClaimAgainAndSoDoesTheNextBoot(t *testing.T) {
	t.Parallel()
	r := newOverRig(t, "LEGION-431")
	close(r.sup.restored)

	over := putOverClaim(t, r.st, r.pool, r.queued("LEGION-431", claim.RoleImplementer))
	loadOverMachine(t, r.sup, over.Token)
	r.awaitEvicted(over.Token, "the machine of the over implementer of LEGION-431 to leave the supervisor")
	if r.bootReads(over.Token) {
		t.Fatalf("the boot's read of live claims names the over claim %s, want it built on demand alone", over.Token)
	}

	r.putStatus("LEGION-431", "in_progress")
	if told := r.toldMoves(); !slices.Equal(told, []overMove{{issue: "LEGION-431", left: false}}) {
		t.Fatalf("the write told the supervisor %+v, want LEGION-431 back in the workflow", told)
	}
	back := testwait.Until(t, "the supervisor to hold the machine of the implementer of LEGION-431 once its issue came back", func() (*supervise.Machine, bool) {
		return r.sup.Machine(over.Token)
	})
	r.settled(over.Token)
	if got := back.Claim(); got.State != supervise.StateQueued || got.Over || got.Session != over.Session {
		t.Fatalf("the machine built again holds %s with over %t and session %q, want queued, not over, its session kept", got.State, got.Over, got.Session)
	}
	r.wantSupervised(over.Token, "the implementer of LEGION-431, no longer over")

	boot, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(boot, r.st, false)
	live, err := r.st.LiveClaims(r.ctx, "legion")
	if err != nil {
		t.Fatalf("the boot's read of live claims: %v", err)
	}
	if _, err := boot.restore(r.ctx, live); err != nil {
		t.Fatalf("restore the live claims: %v", err)
	}
	if _, held := boot.Machine(over.Token); !held {
		t.Fatalf("the next boot holds no machine of %s, want it built with every live claim", over.Token)
	}
}

func TestAnIssueThatComesBackKeepsTheMachineARequestHeldWhileItsClaimWasOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		issue     string
		failReads int32
	}{
		{"the reread lands", "LEGION-441", 0},
		{"the first read of the mark fails", "LEGION-442", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOverRig(t, tc.issue)
			reads := &failingClaimReads{Store: r.st}
			reads.failing.Store(tc.failReads)
			r.sup.deps.Store = reads
			held := make(chan struct{})
			var letGo sync.Once
			release := func() { letGo.Do(func() { close(held) }) }
			t.Cleanup(release)
			r.sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
				if _, rereads := ev.(supervise.OverMoved); rereads {
					<-held
				}
			}

			over := putOverClaim(t, r.st, r.pool, r.queued(tc.issue, claim.RoleImplementer))
			machine, unpin, found, err := r.sup.MachineOf(r.ctx, over.Token)
			if err != nil || !found {
				t.Fatalf("the request's lookup of the over implementer of %s: found=%t err=%v", tc.issue, found, err)
			}
			if got := machine.Claim(); !supervise.ClaimOver(&got) {
				t.Fatalf("fixture: the machine the request holds is %s with over %t, want it over", got.State, got.Over)
			}

			r.setStatus(tc.issue, "in_progress")
			r.sup.takeOverMove(r.ctx, tc.issue, false)
			unpin()
			release()
			r.settled(over.Token)

			if got := reads.failed.Load(); got != tc.failReads {
				t.Fatalf("fixture: %d reads of the claim's row failed, want %d", got, tc.failReads)
			}
			kept, ok := r.sup.Machine(over.Token)
			if !ok {
				t.Fatalf("the supervisor holds no machine of %s once %s came back and the request let go, want the one the request held", over.Token, tc.issue)
			}
			if kept != machine {
				t.Fatalf("the supervisor holds another machine of %s than the one the request held, want that one kept", over.Token)
			}
			if got := kept.Claim(); got.State != supervise.StateQueued || got.Over {
				t.Fatalf("the kept machine holds %s with over %t, want queued and not over", got.State, got.Over)
			}
			if stored := r.stored(over.Token); stored.Over {
				t.Fatalf("the implementer of %s is stored over once its issue came back", tc.issue)
			}
		})
	}
}

type failingClaimReads struct {
	supervise.Store
	failing, failed atomic.Int32
}

func (s *failingClaimReads) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if s.failing.Add(-1) >= 0 {
		s.failed.Add(1)
		return supervise.Claim{}, false, errors.New("the database did not answer the read of the claim")
	}
	return s.Store.ReadClaim(ctx, token)
}

func TestAnIssueThatLeavesWhileAClaimOfItIsAdmittedEvictsTheAdmittedMachine(t *testing.T) {
	t.Parallel()
	r := newOverRig(t, "LEGION-451")
	admitted, proceed := make(chan supervise.Claim, 1), make(chan struct{})
	var letGo sync.Once
	release := func() { letGo.Do(func() { close(proceed) }) }
	t.Cleanup(release)
	r.sup.deps.Store = &admissionHeldAfterCommit{Store: r.st, admitted: admitted, proceed: proceed}

	c := r.queued("LEGION-451", claim.RoleImplementer)
	type creation struct {
		machine *supervise.Machine
		release func()
		err     error
	}
	created := make(chan creation, 1)
	go func() {
		machine, unpin, _, err := r.sup.Create(r.ctx, c)
		created <- creation{machine: machine, release: unpin, err: err}
	}()
	if bound := testwait.Receive(t, "the admission of the implementer of LEGION-451 to commit", admitted); bound.Over {
		t.Fatal("fixture: the admission of a queued claim of an issue in progress answered it over")
	}

	r.setStatus("LEGION-451", record.DoneStatus)
	if stored := r.stored(c.Token); !supervise.ClaimOver(&stored) {
		t.Fatalf("fixture: the implementer of the done LEGION-451 is stored %s with over %t, want it over", stored.State, stored.Over)
	}
	r.sup.takeOverMove(r.ctx, "LEGION-451", true)
	if _, held := r.sup.Machine(c.Token); held {
		t.Fatal("fixture: the supervisor held the admitted machine when it took the move, want the admission still holding it back")
	}
	release()
	got := testwait.Receive(t, "the creation of the implementer of LEGION-451 to return", created)
	if got.err != nil {
		t.Fatalf("admit the implementer of LEGION-451: %v", got.err)
	}
	got.release()
	r.awaitEvicted(c.Token, "the admitted implementer of LEGION-451 to leave the supervisor once its issue is done")
	if mark := got.machine.Claim(); !supervise.ClaimOver(&mark) {
		t.Fatalf("the evicted machine holds %s with over %t, want it over", mark.State, mark.Over)
	}
}

type admissionHeldAfterCommit struct {
	supervise.Store
	admitted chan<- supervise.Claim
	proceed  <-chan struct{}
}

func (s *admissionHeldAfterCommit) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	bound, err := s.Store.AdmitClaim(ctx, c)
	if err != nil {
		return bound, err
	}
	s.admitted <- bound
	<-s.proceed
	return bound, nil
}

func TestAHeldMessageWaitsForARoleWhoseIssueCameBackBeforeItsMachineRereadsItsMark(t *testing.T) {
	t.Parallel()
	r := newOverRig(t, "LEGION-461")
	over := putOverClaim(t, r.st, r.pool, r.queued("LEGION-461", claim.RoleTester))
	machine, unpin, found, err := r.sup.MachineOf(r.ctx, over.Token)
	if err != nil || !found {
		t.Fatalf("the lookup of the over tester of LEGION-461: found=%t err=%v", found, err)
	}
	defer unpin()
	publisher := &holderPublisher{}
	publisher.setAbsent(notify.RoleTopicPrefix + string(over.Token))
	runner := &outbox{supervisor: r.sup, project: "legion", log: quietLogger(), notices: publisher, pool: r.pool, records: record.NewStore()}
	row := leasedOutboxRow(t, r.pool, runner.records, mustOutboxRow(t, "LEGION-461",
		record.RoleMessage{Role: string(over.Token), Body: "a message for the tester"}, time.Now()))
	deliver := func() (bool, error) {
		ended := false
		err := runner.deliverHeld(r.ctx, row, heldMessage{token: over.Token, role: claim.RoleTester,
			what: "the held message", message: "a message for the tester", claimEnded: "ended", delivered: "delivered",
			end: func(_ context.Context, delivered bool, _ uint64) error {
				ended = !delivered
				return nil
			}})
		return ended, err
	}

	if ended, err := deliver(); err != nil || !ended {
		t.Fatalf("control: the held message to the over tester of the done LEGION-461 ended undelivered=%t, %v; want it ended undelivered", ended, err)
	}
	r.setStatus("LEGION-461", "in_progress")
	if got := machine.Claim(); !supervise.ClaimOver(&got) {
		t.Fatalf("fixture: the held machine holds %s with over %t once LEGION-461 came back unread, want the over mark it held", got.State, got.Over)
	}
	if stored := r.stored(over.Token); stored.Over {
		t.Fatal("fixture: the tester of LEGION-461 is stored over once its issue came back")
	}
	ended, err := deliver()
	if ended {
		t.Fatal("the held message to the tester of LEGION-461, whose issue came back, ended undelivered, want it to wait for the role")
	}
	if !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the held message to the tester of LEGION-461, whose issue came back, answered %v, want a wait for the role", err)
	}
}

func awaitOverMachines(t *testing.T, sup *supervisor, keep bool) {
	t.Helper()
	want := 0
	if keep {
		want = 1
	}
	testwait.Eventually(t, fmt.Sprintf("keep=%t: the supervisor to hold %d machines", keep, want), func() bool {
		return sup.count() == want
	})
	requireOverMachines(t, sup, keep)
}

type overRig struct {
	t    *testing.T
	ctx  context.Context
	pool *store.Pool
	st   *store.Store
	sup  *supervisor

	mu   sync.Mutex
	told []overMove
}

type overMove struct {
	issue string
	left  bool
}

func newOverRig(t *testing.T, issues ...string) *overRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, key := range issues {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	}
	st := outboxTreeStore(t, pool, issues...)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	return &overRig{t: t, ctx: context.Background(), pool: pool, st: st, sup: sup}
}

func (r *overRig) queued(issue string, role claim.Role) supervise.Claim {
	token := mustClaimToken(r.t, issue, role)
	return supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: role, Generation: 1,
		State: supervise.StateQueued, Session: "ses-" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl"}
}

func (r *overRig) supervised(c supervise.Claim) {
	r.t.Helper()
	_, release, _, err := r.sup.Create(r.ctx, c)
	if err != nil {
		r.t.Fatalf("admit %s: %v", c.Token, err)
	}
	release()
}

func (r *overRig) running(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	c := r.queued(issue, role)
	c.Session, c.SessionFile = "", ""
	machine, release, _, err := r.sup.Create(r.ctx, c)
	if err != nil {
		r.t.Fatalf("admit %s: %v", c.Token, err)
	}
	defer release()
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: c.Token}); err != nil {
		r.t.Fatalf("launch %s: %v", c.Token, err)
	}
	machine.Wait()
	if err := machine.Handle(r.ctx, supervise.RequestRegister{Claim: c.Token, Generation: machine.Claim().Generation,
		Session: "ses-" + string(c.Token), SessionFile: "/sessions/" + string(c.Token) + ".jsonl"}); err != nil {
		r.t.Fatalf("register the agent of %s: %v", c.Token, err)
	}
	if state := machine.Claim().State; state == supervise.StateQueued || state == supervise.StateFailed {
		r.t.Fatalf("%s is %s after its launch and registration, want it running", c.Token, state)
	}
	return c.Token
}

func (r *overRig) stop(token claim.Token) {
	r.t.Helper()
	machine, release, found, err := r.sup.MachineOf(r.ctx, token)
	if err != nil || !found {
		r.t.Fatalf("find the machine of %s to stop: found=%t err=%v", token, found, err)
	}
	defer release()
	if err := machine.Handle(r.ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		r.t.Fatalf("stop %s: %v", token, err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Session == "" {
		r.t.Fatalf("%s after its stop is %s on session %q, want queued with its session kept", token, got.State, got.Session)
	}
}

func (r *overRig) setStatus(issue, status string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update issues set status = $2 where key = $1`, issue, status); err != nil {
		r.t.Fatalf("set the status of %s to %s: %v", issue, status, err)
	}
}

func (r *overRig) putStatus(issue, status string) {
	r.t.Helper()
	w := &workflowRuntime{}
	w.overSupervisor.Store(r.sup)
	records := projectRecords{Store: record.NewStore(), project: "LEGION", overMoved: func(moved string, left bool) {
		r.mu.Lock()
		r.told = append(r.told, overMove{issue: moved, left: left})
		r.mu.Unlock()
		w.overMoved(moved, left)
	}}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if recorded == nil {
			return fmt.Errorf("no record of %s", issue)
		}
		recorded.Status = status
		return records.PutStanding(ctx, tx, *recorded, record.PhaseCopy{Phase: recorded.Phase, Hold: recorded.Hold})
	}); err != nil {
		r.t.Fatalf("write %s at %s through the records: %v", issue, status, err)
	}
}

func (r *overRig) toldMoves() []overMove {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.told)
}

func (r *overRig) stored(token claim.Token) supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ClaimOfProject(r.ctx, "legion", token)
	if err != nil || !found {
		r.t.Fatalf("read the stored claim %s: found=%t err=%v", token, found, err)
	}
	return c
}

func (r *overRig) bootReads(token claim.Token) bool {
	r.t.Helper()
	live, err := r.st.LiveClaims(r.ctx, "legion")
	if err != nil {
		r.t.Fatalf("read the live claims: %v", err)
	}
	return slices.ContainsFunc(live, func(c supervise.Claim) bool { return c.Token == token })
}

func (r *overRig) settled(token claim.Token) {
	r.t.Helper()
	done := make(chan struct{})
	r.sup.drained(token, done)
	testwait.Receive(r.t, "the machine of "+string(token)+" to decide the events posted to it", done)
}

func (r *overRig) wantSupervised(token claim.Token, what string) {
	r.t.Helper()
	if _, held := r.sup.Machine(token); !held {
		r.t.Fatalf("the supervisor holds no machine of %s: %s", token, what)
	}
}

func (r *overRig) awaitEvicted(token claim.Token, what string) {
	r.t.Helper()
	testwait.Eventually(r.t, what, func() bool {
		_, held := r.sup.Machine(token)
		return !held
	})
}
