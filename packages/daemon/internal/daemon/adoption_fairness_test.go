package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnOverdueAdoptionGoesBeforeTheHoldingClaimsNextPrompt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		wait              time.Duration
		wantHolderPrompts int
		refuseLease       bool
	}{
		{"before the limit the holder can take its next prompt", adoptionBackgroundBound - 2*time.Minute, 1, false},
		{"past the limit the holder yields to the adoption", adoptionBackgroundBound + time.Minute, 0, false},
		{"a refused lease write does not give up priority", adoptionBackgroundBound + time.Minute, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			clock := &heldClock{at: fleetStart}
			rig.sup.deps.Clock = clock
			rig.sup.deps.AdoptionBackgroundLimit = adoptionBackgroundBound
			gate := rig.gateAdoptions()
			allowWake := make(chan struct{})
			letWakesGo := sync.OnceFunc(func() { close(allowWake) })
			t.Cleanup(letWakesGo)
			// Keep the scripted decision order while the lease also queues real wake events.
			rig.sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
				if _, ok := ev.(supervise.IssueTurnEnded); ok {
					<-allowWake
				}
			}
			var refuseNext atomic.Bool
			refused := &pgconn.PgError{Code: "23514", Message: "copy lease write refused"}
			claims := rig.sup.deps.Store.(*outboxClaimStore)
			if tc.refuseLease {
				rig.sup.deps.TakeAdoption = func(adoption supervise.AdoptionCopy) (claim.Token, bool) {
					holder, taken := rig.sup.takeAdoption(adoption)
					if taken && refuseNext.Swap(false) {
						claims.refuse(refused)
					}
					return holder, taken
				}
			}
			holderConn, waiterConn := fake.NewConn(), fake.NewConn()
			holder, holding := rig.ready(claim.RoleTester, holderConn)
			waiter, waiting := rig.ready(claim.RoleImplementer, waiterConn)
			handle := func(m *supervise.Machine, ev supervise.Event) {
				t.Helper()
				if err := m.Handle(rig.ctx, ev); err != nil {
					t.Fatalf("handle %T for %s: %v", ev, m.Claim().Token, err)
				}
				m.Wait()
			}
			clock.advance(time.Minute)
			handle(holding, supervise.StreamTurnStart{Claim: holder})
			handle(waiting, supervise.RequestDeliver{Claim: waiter, Task: "implement the plan", ID: "outbox:1", Phase: phase.Implementing, Generation: 1})
			// The holder's next input reaches it before the waiting machine handles the old turn's end.
			clock.advance(time.Minute)
			handle(holding, supervise.StreamTurnEnd{Claim: holder})
			clock.advance(time.Second)
			handle(holding, supervise.StreamTurnStart{Claim: holder})
			clock.advance(tc.wait)
			handle(waiting, supervise.IssueTurnEnded{Claim: waiter})
			if got := rig.adoptions(); got != 0 {
				t.Fatalf("made %d adoptions while the tester was in a turn; want none", got)
			}
			handle(holding, supervise.RequestDeliver{Claim: holder, Task: "next prompt", ID: "outbox:2"})
			handle(holding, supervise.StreamTurnEnd{Claim: holder})
			if got := len(holderConn.Prompts()); got != tc.wantHolderPrompts {
				t.Fatalf("holder took %d prompts before the waiting adoption; want %d", got, tc.wantHolderPrompts)
			}
			if tc.refuseLease {
				refuseNext.Store(true)
				err := waiting.Handle(rig.ctx, supervise.IssueTurnEnded{Claim: waiter})
				claims.refuse(nil)
				if !errors.Is(err, refused) || rig.adoptions() != 0 {
					t.Fatalf("the adoption attempt must return the lease refusal before adopting, got %v", err)
				}
				handle(holding, supervise.IssueTurnEnded{Claim: holder})
				if got := holderConn.Prompts(); len(got) != 0 {
					t.Fatalf("the holder overtook the adoption after the refused lease write: %+v", got)
				}
			}
			letWakesGo()
			if tc.wantHolderPrompts != 0 {
				return
			}
			if err := waiting.Handle(rig.ctx, supervise.IssueTurnEnded{Claim: waiter}); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the waiting claim to reach its adoption", gate.entered)
			handle(holding, supervise.IssueTurnEnded{Claim: holder})
			promptsDuringAdoption := len(holderConn.Prompts())
			close(gate.release)
			waiting.Wait()
			if promptsDuringAdoption != 0 {
				t.Fatalf("holder took %d prompts while the working copy was being adopted", promptsDuringAdoption)
			}
			if sent := waiterConn.Prompts(); len(sent) != 1 || sent[0].DeliveryID != "outbox:1" || rig.adoptions() != 1 {
				t.Fatalf("the waiting task got prompts %+v and %d adoptions, want one adoption and its own prompt", sent, rig.adoptions())
			}
			done := make(chan struct{})
			rig.sup.drained(holder, done)
			testwait.Receive(t, "the holder to decide the release of its next prompt", done)
			holding.Wait()
			if sent := holderConn.Prompts(); len(sent) != 1 || sent[0].DeliveryID != "outbox:2" {
				t.Fatalf("the holder got prompts %+v after adoption, want its deferred prompt once", sent)
			}
		})
	}
}

func TestAnAdoptionDoesNotOvertakeOneLongTurn(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	clock := &heldClock{at: fleetStart}
	rig.sup.deps.Clock = clock
	rig.sup.deps.AdoptionBackgroundLimit = adoptionBackgroundBound
	holder, holding := rig.ready(claim.RoleImplementer, fake.NewConn())
	conn := fake.NewConn()
	waiter, waiting := rig.ready(claim.RoleTester, conn)
	handle := func(m *supervise.Machine, ev supervise.Event) {
		t.Helper()
		if err := m.Handle(rig.ctx, ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, m.Claim().Token, err)
		}
		m.Wait()
	}
	clock.advance(time.Minute)
	handle(holding, supervise.StreamTurnStart{Claim: holder})
	handle(waiting, supervise.RequestDeliver{Claim: waiter, Task: "test the branch", ID: "outbox:1", Phase: phase.Testing, Generation: 1})
	if rig.adoptions() != 0 || len(conn.Prompts()) != 0 {
		t.Fatal("the tester took the working copy before the limit during an open turn")
	}
	clock.advance(adoptionBackgroundBound + time.Minute)
	handle(waiting, supervise.IssueTurnEnded{Claim: waiter})
	if rig.adoptions() != 0 || len(conn.Prompts()) != 0 {
		t.Fatal("the tester took the working copy past the limit during the same open turn")
	}
	handle(holding, supervise.StreamTurnEnd{Claim: holder})
	handle(waiting, supervise.IssueTurnEnded{Claim: waiter})
	if rig.adoptions() != 1 || len(conn.Prompts()) != 1 {
		t.Fatal("the tester did not take the working copy after the long turn ended")
	}
}

func TestEnvoyPublicationsWaitForAnOverdueAdoption(t *testing.T) {
	t.Parallel()
	for _, finish := range []string{"after adoption", "after the waiting process ends", "after the issue leaves the waiting task's run"} {
		t.Run(finish, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			clock := &heldClock{at: fleetStart}
			rig.sup.deps.Clock = clock
			rig.sup.deps.AdoptionBackgroundLimit = adoptionBackgroundBound
			var taskStands atomic.Bool
			taskStands.Store(true)
			rig.sup.deps.StepStands = func(context.Context, supervise.Claim, supervise.Delivery) (bool, error) {
				return taskStands.Load(), nil
			}
			holder, holding := rig.ready(claim.RoleTester, fake.NewConn())
			waiter, waiting := rig.ready(claim.RoleImplementer, fake.NewConn())
			architect, _ := rig.ready(claim.RoleArchitect, fake.NewConn())
			handle := func(m *supervise.Machine, ev supervise.Event) {
				t.Helper()
				if err := m.Handle(rig.ctx, ev); err != nil {
					t.Fatalf("handle %T for %s: %v", ev, m.Claim().Token, err)
				}
				m.Wait()
			}
			clock.advance(time.Minute)
			handle(holding, supervise.StreamTurnStart{Claim: holder})
			handle(waiting, supervise.RequestDeliver{Claim: waiter, Task: "implement", ID: "outbox:1", Phase: phase.Implementing, Generation: 1})
			pub := &hookPublisher{}
			box := &outbox{supervisor: rig.sup, notices: pub, now: clock.Now}
			topic := notify.RoleTopicPrefix + string(holder)
			if _, err := box.publishTo(rig.ctx, topic, "before", nil, "before"); err != nil {
				t.Fatalf("publish before the limit: %v", err)
			}
			clock.advance(adoptionBackgroundBound + time.Minute)
			handle(waiting, supervise.IssueTurnEnded{Claim: waiter})
			if _, err := box.publishTo(rig.ctx, topic, "notice", nil, "notice"); err == nil {
				t.Error("ordinary notice passed the gate")
			}
			row := record.OutboxRow{ID: 1, Issue: holding.Claim().Issue, CreatedAt: clock.Now()}
			kept := keptRoleMessage{role: claim.RoleTester, message: "kept"}
			ended, keptErr := box.publishKeptToRole(rig.ctx, row, holder, kept)
			if ended != nil || keptErr == nil {
				t.Fatalf("kept notice did not defer: %v, %v", ended, keptErr)
			}
			waitingTopic := notify.RoleTopicPrefix + string(waiter)
			var adoptionWait roleAdoptionWait
			if _, err := box.publishTo(rig.ctx, waitingTopic, "notice to waiter", nil, "waiter-notice"); !errors.As(err, &adoptionWait) {
				t.Errorf("ordinary notice to the overdue waiter did not wait: %v", err)
			}
			if _, err := box.publishKept(rig.ctx, waitingTopic, "kept notice to waiter", nil, "waiter-kept"); !errors.As(err, &adoptionWait) {
				t.Errorf("kept notice to the overdue waiter did not wait: %v", err)
			}
			if got := pub.published(); len(got) != 1 || got[0].key != "before" {
				t.Fatalf("Envoy got %+v while an older adoption waited, want the pre-limit control only", got)
			}
			if _, err := box.publishTo(rig.ctx, notify.RoleTopicPrefix+string(architect), "stall notice", nil, "stall"); err != nil {
				t.Fatalf("the architect must still be told about the turn hold: %v", err)
			}
			switch finish {
			case "after the waiting process ends":
				handle(waiting, supervise.RequestSuspend{Claim: waiter, By: supervise.SuspendedByOperator, Reason: "test ends the waiting process"})
			case "after the issue leaves the waiting task's run":
				taskStands.Store(false)
				handle(waiting, supervise.IssueTurnEnded{Claim: waiter})
				if waiting.Claim().Pending != nil || rig.adoptions() != 0 {
					t.Fatal("the ended run's task was not withdrawn without adoption")
				}
			default:
				handle(holding, supervise.StreamTurnEnd{Claim: holder})
				handle(waiting, supervise.IssueTurnEnded{Claim: waiter})
			}
			row.CreatedAt = clock.Now().Add(-keptRoleMessageHoldBound)
			if ended, err := box.publishKeptToRole(rig.ctx, row, holder, kept); err != nil || ended == nil {
				t.Fatalf("an ordinary overdue kept notice must expire: %v, %v", ended, err)
			}
			row.LastError = keptErr.Error()
			if _, ok := keptErr.(roleAdoptionWait); !ok {
				t.Fatalf("the queued executor wrapped the adoption wait: %v", keptErr)
			}
			if _, err := box.publishTo(rig.ctx, topic, "notice", nil, "notice"); err != nil {
				t.Fatalf("publish the deferred notice: %v", err)
			}
			if ended, err := box.publishKeptToRole(rig.ctx, row, holder, kept); err != nil || ended != nil {
				t.Fatalf("publish the deferred kept notice after its hour: %v, %v", ended, err)
			}
			if got := pub.published(); len(got) != 4 || got[2].key != "notice" || got[3].key != record.OutboxKey(row.ID) {
				t.Fatalf("Envoy got %+v after the wait, want the same two deferred notices once", got)
			}
		})
	}
}

// Refuse a replacement without replacing the store that records the process's end.
type adoptionNoRelaunch struct{ *store.Store }

func (s adoptionNoRelaunch) CheckLaunch(context.Context, supervise.Claim) error {
	return errRelaunchRefused
}

func TestAnEndedLaunchsReportCannotHoldAdoptionAfterRestore(t *testing.T) {
	t.Parallel()
	r := newWiredFleetRig(t, func(s *supervisor) {
		adoptingAsTheDaemonDoes(s)
		s.deps.Store = adoptionNoRelaunch{s.store}
	}, fleetIssue{key: fleetIssueA, phase: phase.Testing, pod: fleetPodA, roles: []claim.Role{claim.RoleImplementer, claim.RoleTester}})
	writer := r.machineOf(fleetIssueA, claim.RoleImplementer)
	c := writer.Claim()
	activity := claim.SessionActivity{At: r.clock.Now(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
	if known, err := r.sup.store.PutClaimActivity(r.ctx, c.Token, c.Generation, activity); err != nil || !known {
		t.Fatalf("record running work from the live process: known=%v, %v", known, err)
	}
	waiter := r.token(fleetIssueA, claim.RoleTester)
	if held, err := r.sup.claimBackgroundWork(r.ctx, supervise.AdoptionCopy{Issue: fleetIssueA, Branch: "legion/" + fleetIssueA, Claim: waiter}); err != nil || held.Holder != c.Token {
		t.Fatalf("live launch did not hold adoption: %+v, %v", held, err)
	}
	if err := writer.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true,
	}}); err != nil && !errors.Is(err, errRelaunchRefused) {
		t.Fatalf("report the displaced process: %v", err)
	}
	if got := writer.Claim(); got.Generation != c.Generation || got.ProcessEndedAt().IsZero() {
		t.Fatalf("the observed end did not stand at the old generation: %+v", got)
	}
	// An older daemon sharing the database can write the end without clearing the live
	// report after another project has already applied the migration.
	if _, err := r.sup.store.Pool().Exec(r.ctx, `update claims set
		activity_at = $2, activity_background = true, activity_background_since = $2, activity_kinds = 'async-job',
		ending_activity = null where token = $1`, string(c.Token), activity.At); err != nil {
		t.Fatal(err)
	}
	r = r.restart()
	var stale bool
	if err := r.sup.store.Pool().QueryRow(r.ctx, `select activity_at is not null or activity_background from claims where token = $1`, string(c.Token)).Scan(&stale); err != nil || stale {
		t.Errorf("restore left an earlier daemon's ended-process report live: %v, %v", stale, err)
	}
	if saved, known, err := r.sup.store.EndingClaimActivity(r.ctx, c.Token, c.Generation); err != nil || !known || !saved.Background {
		t.Errorf("restore lost the ended process's report for teardown: %+v, %v, %v", saved, known, err)
	}
	r.handle(fleetIssueA, claim.RoleTester, supervise.RequestDeliver{Claim: waiter, Task: "test the branch", ID: "outbox:1", Phase: phase.Testing, Generation: 1})
	r.sent(fleetIssueA, claim.RoleTester)
	if got := r.prompts(fleetIssueA, claim.RoleTester); len(got) != 1 || len(adoptionsOf(r.rt, waiter)) != 1 {
		t.Fatalf("after restoring the ended launch, the waiter got prompts %+v and %d adoptions; the dead process's report must not hold it", got, len(adoptionsOf(r.rt, waiter)))
	}
}

func TestAnEarlierDaemonCanFindTheReportingProcessAliveBeforeRestore(t *testing.T) {
	t.Parallel()
	r := newWiredFleetRig(t, adoptingAsTheDaemonDoes, fleetIssue{
		key: fleetIssueA, phase: phase.Testing, pod: fleetPodA, roles: []claim.Role{claim.RoleImplementer, claim.RoleTester},
	})
	holder := r.claimOf(fleetIssueA, claim.RoleImplementer)
	activity := claim.SessionActivity{At: r.clock.Now(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
	if known, err := r.sup.store.PutClaimActivity(r.ctx, holder.Token, holder.Generation, activity); err != nil || !known {
		t.Fatalf("record the live job: known=%v, %v", known, err)
	}
	holder.ProcessEnded = supervise.EndedProcess{At: r.clock.Now(), Generation: holder.Generation, Incarnation: holder.Locator.Incarnation}
	if err := r.sup.store.PutClaim(r.ctx, holder); err != nil {
		t.Fatal(err)
	}
	if saved, known, err := r.sup.store.EndingClaimActivity(r.ctx, holder.Token, holder.Generation); err != nil || !known || !saved.Background {
		t.Fatalf("record the report of the ended process: %+v, %v, %v", saved, known, err)
	}
	// The earlier writer can clear the recorded end but does not know about the saved report.
	if _, err := r.pool.Exec(r.ctx, `update claims set state = 'idle',
		process_ended_at = null, process_ended_generation = 0, process_ended_incarnation = ''
		where token = $1`, string(holder.Token)); err != nil {
		t.Fatal(err)
	}
	r = r.restart()
	waiter := r.token(fleetIssueA, claim.RoleTester)
	r.handle(fleetIssueA, claim.RoleTester, supervise.RequestDeliver{Claim: waiter, Task: "test the branch", ID: "outbox:1", Phase: phase.Testing, Generation: 1})
	r.sent(fleetIssueA, claim.RoleTester)
	if got := r.prompts(fleetIssueA, claim.RoleTester); len(got) != 0 || len(adoptionsOf(r.rt, waiter)) != 0 {
		t.Errorf("the waiter adopted before the restored process finished its reported job: %+v", got)
	}
	if got := r.claimOf(fleetIssueA, claim.RoleImplementer); !got.ActivityBackground || !got.ActivityAt.Equal(activity.At) {
		t.Errorf("the restored process lost its live report: %s, %v", got.ActivityAt, got.ActivityBackground)
	}
}

type adoptionPriorityRig struct {
	*issueRig
	holder, waiter   claim.Token
	holding, waiting *supervise.Machine
	holderConn       *fake.Conn
}

func newAdoptionPriorityRig(t *testing.T, workingCopy func(context.Context, supervise.Claim, supervise.Delivery) (string, []byte, error)) *adoptionPriorityRig {
	t.Helper()
	rig := newIssueRig(t)
	clock := &heldClock{at: fleetStart}
	rig.sup.deps.Clock = clock
	rig.sup.deps.AdoptionBackgroundLimit = adoptionBackgroundBound
	rig.sup.deps.WorkingCopy = workingCopy
	r := &adoptionPriorityRig{issueRig: rig, holderConn: fake.NewConn()}
	r.holder, r.holding = rig.ready(claim.RoleTester, r.holderConn)
	r.waiter, r.waiting = rig.ready(claim.RoleImplementer, fake.NewConn())
	clock.advance(time.Minute)
	r.decide(r.holding, supervise.StreamTurnStart{Claim: r.holder})
	r.decide(r.waiting, supervise.RequestDeliver{Claim: r.waiter, Task: "implement", ID: "outbox:1", Phase: phase.Implementing, Generation: 1})
	clock.advance(adoptionBackgroundBound + time.Minute)
	r.decide(r.waiting, supervise.IssueTurnEnded{Claim: r.waiter})
	return r
}

func (r *adoptionPriorityRig) decide(m *supervise.Machine, ev supervise.Event) {
	r.t.Helper()
	if err := m.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T for %s: %v", ev, m.Claim().Token, err)
	}
	m.Wait()
}

func TestAnOverdueAdoptionDoesNotWithholdPodUpdateAsks(t *testing.T) {
	t.Parallel()
	const round = "pod:before-replacement"
	r := newAdoptionPriorityRig(t, nil)
	r.decide(r.holding, supervise.PodUpdateOpen{Claim: r.holder, Round: round, Reasons: "image update"})
	r.decide(r.waiting, supervise.PodUpdateOpen{Claim: r.waiter, Round: round, Reasons: "image update"})
	pub := &hookPublisher{}
	box := &outbox{supervisor: r.sup, notices: pub, log: quietLogger(), project: r.project}
	for i, m := range []*supervise.Machine{r.holding, r.waiting} {
		c := m.Claim()
		row := record.OutboxRow{ID: int64(i + 1), Issue: c.Issue}
		if err := box.updateAsk(r.ctx, row, record.UpdateAsk{Claim: c.Token, Role: c.Role, Round: round, Pod: "before-replacement"}); err != nil {
			t.Errorf("publish the update ask to %s: %v", c.Token, err)
		}
		if got := m.Claim().UpdateTaskedAt; got == nil {
			t.Errorf("update ask to %s was not marked delivered", c.Token)
		}
	}
	if got := pub.published(); len(got) != 2 || got[0].topic != notify.RoleTopicPrefix+string(r.holder) ||
		got[1].topic != notify.RoleTopicPrefix+string(r.waiter) {
		t.Fatalf("Envoy got %+v, want both roles asked before the adoption", got)
	}
}

func TestAnUnrelatedTurnOfTheOverdueWaiterDoesNotGiveUpItsPriority(t *testing.T) {
	t.Parallel()
	r := newAdoptionPriorityRig(t, nil)
	r.decide(r.waiting, supervise.StreamTurnStart{Claim: r.waiter})
	if c := r.waiting.Claim(); c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the host's turn was not independent of the waiting delivery: %+v", c.Pending)
	}
	r.decide(r.holding, supervise.RequestDeliver{Claim: r.holder, ID: "outbox:2", Task: "next prompt"})
	r.decide(r.holding, supervise.StreamTurnEnd{Claim: r.holder})
	if got := r.holderConn.Prompts(); len(got) != 0 {
		t.Errorf("the holder overtook the waiting adoption while the waiter was in an unrelated turn: %+v", got)
	}
	r.decide(r.waiting, supervise.StreamTurnEnd{Claim: r.waiter})
	if n := r.adoptions(); n != 1 {
		t.Errorf("the waiter made %d adoptions after its own turn, want one", n)
	}
}

func TestAnOverdueAdoptionReleasesPriorityWhenItsTaskCannotBeRendered(t *testing.T) {
	t.Parallel()
	badNews := errors.New("cannot decode the task news")
	r := newAdoptionPriorityRig(t, func(_ context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
		if c.Role == claim.RoleImplementer {
			return "", nil, badNews
		}
		return d.Task, d.News, nil
	})
	pub := &hookPublisher{}
	box := &outbox{supervisor: r.sup, notices: pub, log: quietLogger(), project: r.project}
	topic := notify.RoleTopicPrefix + string(r.holder)
	var adoptionWait roleAdoptionWait
	if _, err := box.publishTo(r.ctx, topic, "notice before the failed adoption", nil, "before"); !errors.As(err, &adoptionWait) {
		t.Fatalf("the overdue task did not hold the first notice: %v", err)
	}
	r.decide(r.holding, supervise.StreamTurnEnd{Claim: r.holder})
	if err := r.waiting.Handle(r.ctx, supervise.IssueTurnEnded{Claim: r.waiter}); !errors.Is(err, badNews) {
		t.Fatalf("expected the pending task's render to fail: %v", err)
	}
	if got := r.waiting.Claim().Pending; got == nil || got.ID != "outbox:1" || r.adoptions() != 0 {
		t.Fatalf("the failed render must leave the same task unsent: %+v", got)
	}
	if _, err := box.publishTo(r.ctx, topic, "notice after the failed adoption", nil, "after"); err != nil {
		t.Errorf("a task that cannot be rendered still holds notices: %v", err)
	}
	if got := pub.published(); len(got) != 1 || got[0].key != "after" {
		t.Errorf("emitted notices = %+v, want only the one after the failed render", got)
	}
}
