package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type releaseRefusingStore struct {
	*outboxClaimStore
	mu     sync.Mutex
	refuse map[claim.Token]bool
}

func (s *releaseRefusingStore) PutClaim(ctx context.Context, c supervise.Claim) error {
	s.mu.Lock()
	refuse := c.State == supervise.StateQueued && s.refuse[c.Token]
	delete(s.refuse, c.Token)
	s.mu.Unlock()
	if refuse {
		return &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
			Severity: "ERROR", ConstraintName: "claims_state_check"}
	}
	return s.outboxClaimStore.PutClaim(ctx, c)
}

const bootRigProbe = testWakeInterval / 2

type bootRig struct {
	t      *testing.T
	sup    *supervisor
	rt     *fake.Runtime
	pacer  *wakepace.Pacer
	clock  *waveClock
	start  time.Time
	claims []supervise.Claim
	s      *supervision
}

func newBootRig(t *testing.T, n int, store supervise.Store, restored ...supervise.Claim) *bootRig {
	t.Helper()
	return newBootRigEdited(t, n, store, nil, restored...)
}

func newBootRigEdited(t *testing.T, n int, store supervise.Store, edit func([]supervise.Claim), restored ...supervise.Claim) *bootRig {
	t.Helper()
	project, _ := claim.ProjectToken("legion")
	clock := newWaveClock()
	r := &bootRig{t: t, rt: fake.NewRuntime(), clock: clock, start: clock.Now()}
	for i := range n {
		issue := fmt.Sprintf("LEGION-%d", i+1)
		token, err := claim.NewToken(project, issue, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		r.claims = append(r.claims, supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleTester,
			Generation: 1, State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(),
			Pending: &supervise.Delivery{ID: fmt.Sprintf("row-%d", i+1), Task: "test the change", QueuedAt: r.start.Add(-time.Duration(i+1) * time.Minute)}})
	}
	if edit != nil {
		edit(r.claims)
	}
	r.claims = append(r.claims, restored...)
	for _, c := range r.claims {
		if err := store.PutClaim(context.Background(), supervise.StoredClaim(c)); err != nil {
			t.Fatal(err)
		}
		if c.Pending != nil {
			if err := store.PutDelivery(context.Background(), c.Token, *c.Pending); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.sup = newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
	r.sup.deps = supervise.Deps{
		Runtime: r.rt, Conns: fake.NewConns(), Store: store, Specs: outboxSpecs{}, Clock: clock, Log: quietLogger(),
		Tasks:          supervisorTasks(r.sup),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Hour, RegistrationIntervals: 2, RPC: time.Second, Probe: bootRigProbe, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		WakePace:       wakePaceOf(wakepace.New(testWakeRate, testWakeBurst, nil), clock),
	}
	r.pacer = r.sup.deps.WakePace.Pacer
	t.Cleanup(r.sup.stop)
	unfinished, err := r.sup.restore(context.Background(), r.claims)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(unfinished) != n {
		t.Fatalf("the unfinished launches = %v, want all %d claims", unfinished, n)
	}
	r.s = &supervision{log: quietLogger(), supervisor: r.sup, refreshGate: supervise.NewRefreshGate(0)}
	return r
}

func (r *bootRig) wantSpawned(want ...int) {
	r.t.Helper()
	if got := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); got != len(want) {
		r.t.Fatalf("the boot made %d launches, want %d, of claims %v", got, len(want), want)
	}
	for _, i := range want {
		if got := len(launchesOf(r.rt, r.claims[i].Token)); got != 1 {
			r.t.Fatalf("the boot launched %s %d times, want once", r.claims[i].Token, got)
		}
	}
}

func (r *bootRig) wantWaitingAt(i, k int) {
	r.t.Helper()
	m, _ := r.sup.Machine(r.claims[i].Token)
	held := m.View().WakeWaiting
	want := r.start.Add(time.Duration(k) * testWakeInterval)
	if held == nil || !held.At.Equal(want) {
		r.t.Fatalf("%s, owed since %s, holds wake %+v, want one due at %s, turn %d from the start",
			r.claims[i].Token, r.claims[i].Pending.QueuedAt.Format(time.TimeOnly), held, want, k)
	}
}

func (r *bootRig) wantNextTurn(k int) {
	r.t.Helper()
	probe := r.pacer.Join(wakepace.Second)
	defer probe.Leave()
	if next, want := probe.Estimate(), r.start.Add(time.Duration(k)*testWakeInterval); !next.Equal(want) {
		r.t.Fatalf("the next place is due at %s, want %s", next, want)
	}
}

func TestABootRelaunchesUnfinishedLaunchesInTheOrderTheirWorkWasOwed(t *testing.T) {
	t.Parallel()
	const n = 6
	r := newBootRig(t, n, &outboxClaimStore{})

	if refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims))); len(refused) != 0 {
		t.Fatalf("the relaunch refused %v", refused)
	}

	r.wantSpawned(n - 1)
	for i := n - 2; i >= 0; i-- {
		r.wantWaitingAt(i, n-1-i)
	}
	r.wantNextTurn(n)
}

func TestABootRelaunchesRecordedDeathsAheadOfTheUnfinishedLaunches(t *testing.T) {
	t.Parallel()
	const n = 4
	r := newBootRig(t, n, &outboxClaimStore{}, recordedDeathOwed(t, time.Now().UTC().Add(-150*time.Second)))
	dead := n
	if _, out := r.pacer.Join(wakepace.Second).Let(); !out {
		t.Fatal("the fresh pacer's first place waits, want it let out at its join")
	}

	if refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims[:n])), r.claims[dead].Token); len(refused) != 0 {
		t.Fatalf("the relaunch refused %v", refused)
	}

	r.wantSpawned()
	r.wantWaitingAt(dead, 1)
	for i := n - 1; i >= 0; i-- {
		r.wantWaitingAt(i, n+1-i)
	}
	r.wantNextTurn(n + 2)
	m, _ := r.sup.Machine(r.claims[dead].Token)
	if got := m.View().Claim.Budgets; got.Deaths != 1 || got.LaunchFailures != 1 {
		t.Fatalf("the recorded death's claim has budgets %+v, want the one death the previous daemon charged and its one launch failure", got)
	}
}

func TestABootRelaunchGivesEachRecordedDeathATurnInItsPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unfinished int
		reconciled bool
	}{
		{name: "the boot reconciled its orphans", unfinished: 4, reconciled: true},
		{name: "the boot's reconciliation failed", unfinished: 0, reconciled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBootRig(t, tc.unfinished, &outboxClaimStore{}, recordedDeathOwed(t, time.Now().UTC().Add(-150*time.Second)))
			dead := r.claims[tc.unfinished].Token
			deaths := recordedDeaths(r.claims)
			if !slices.Equal(deaths, []claim.Token{dead}) {
				t.Fatalf("the boot reads the recorded deaths %v, want %s alone", deaths, dead)
			}
			if _, out := r.pacer.Join(wakepace.Second).Let(); !out {
				t.Fatal("the fresh pacer's first place waits, want it let out at its join")
			}
			tokens := unfinishedOf(r.claims[:tc.unfinished])
			r.s.plan.orphanSweep = time.Hour

			r.s.relaunchUnfinished(tokens, deaths, tc.reconciled)
			r.s.wg.Wait()

			r.wantSpawned()
			m, _ := r.sup.Machine(dead)
			if m.View().WakeWaiting == nil {
				t.Fatalf("the recorded death %s holds no wake after the boot's relaunch, want one waiting at a turn of its pass", dead)
			}
			for _, token := range tokens {
				launch, _ := r.sup.Machine(token)
				if launch.View().WakeWaiting == nil {
					t.Fatalf("the unfinished launch %s holds no wake after the boot's relaunch, want one waiting at a turn of its pass", token)
				}
			}
			r.wantNextTurn(1 + len(tokens) + len(deaths))
		})
	}
}

func TestABootPlacesNoRelaunchForARecordedDeathWithAHeldSuspension(t *testing.T) {
	t.Parallel()
	const n = 4
	r := newBootRig(t, n, &outboxClaimStore{}, recordedDeathOwed(t, time.Now().UTC().Add(-150*time.Second)))
	dead := r.claims[n].Token
	m, _ := r.sup.Machine(dead)
	if err := m.Handle(context.Background(), supervise.RequestSuspend{Claim: dead, By: supervise.SuspendedByOperator}); err != nil && !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatal(err)
	}
	if !m.View().Claim.SuspensionHeld {
		t.Fatalf("the operator's suspension of the restored working claim is not held, state %s", m.View().Claim.State)
	}

	if refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims[:n])), dead); len(refused) != 0 {
		t.Fatalf("the relaunch refused %v", refused)
	}

	r.wantSpawned(n - 1)
	for i := n - 2; i >= 0; i-- {
		r.wantWaitingAt(i, n-1-i)
	}
	r.wantNextTurn(n)
	if held := m.View().WakeWaiting; held != nil {
		t.Fatalf("the suspended claim waits on wake %+v, want none: its death's report ends the hold", *held)
	}
}

func recordedDeathOwed(t *testing.T, owed time.Time) supervise.Claim {
	t.Helper()
	project, _ := claim.ProjectToken("legion")
	token, err := claim.NewToken(project, "LEGION-90", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	c := liveClaim(90, token, api.DaemonAPIVersion())
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, project, "LEGION-90", "LEGION-90", claim.RoleImplementer
	c.DeathCharged, c.Budgets.Deaths, c.LastDeathCause = true, 1, "gone: pane %90 is gone"
	c.Pending = &supervise.Delivery{ID: "row-90", Task: "implement the change", QueuedAt: owed, ConfirmedAt: owed, Interrupted: true}
	return c
}

func TestABootRelaunchOfAClaimHoldingOnlyItsRelaunchNoticeGoesBehindOwedWork(t *testing.T) {
	t.Parallel()
	const n = 4
	r := newBootRigEdited(t, n, &outboxClaimStore{}, func(claims []supervise.Claim) {
		claims[n-1].Pending.ID = "relaunch:the-last-process-ended"
	})

	if refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims))); len(refused) != 0 {
		t.Fatalf("the relaunch refused %v", refused)
	}

	r.wantSpawned(n - 2)
	r.wantWaitingAt(n-3, 1)
	r.wantWaitingAt(n-4, 2)
	r.wantWaitingAt(n-1, 3)
}

func TestABootRelaunchWhoseReleaseIsRefusedKeepsItsTurnForTheRetry(t *testing.T) {
	t.Parallel()
	const n = 4
	store := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, n, store)
	third := r.claims[1].Token
	store.refuse = map[claim.Token]bool{third: true}

	refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims)))

	if place, kept := refused[third]; len(refused) != 1 || !kept || !place.Estimate().Equal(r.start.Add(2*testWakeInterval)) {
		t.Fatalf("the relaunch refused %v, want only %s, keeping its place, due two intervals on", refused, third)
	}
	r.wantSpawned(n - 1)
	r.wantWaitingAt(2, 1)
	r.wantWaitingAt(0, 3)

	r.clock.advance(bootRigProbe)
	if again := r.s.launchUnfinished(context.Background(), refused); len(again) != 0 {
		t.Fatalf("the retry refused %v", again)
	}

	r.wantSpawned(n - 1)
	r.wantWaitingAt(1, 2)
	r.wantNextTurn(n)
}

func TestABootRelaunchRefusedPastItsTurnIsPacedAgainAtTheRetry(t *testing.T) {
	t.Parallel()
	const n = 4
	store := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, n, store)
	oldest, second := r.claims[n-1].Token, r.claims[n-2].Token
	store.refuse = map[claim.Token]bool{oldest: true, second: true}

	refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims)))
	if len(refused) != 2 {
		t.Fatalf("the relaunch refused %v, want %s and %s", refused, oldest, second)
	}
	for range 10 {
		r.clock.advance(testWakeInterval)
	}
	for _, c := range r.claims {
		m, _ := r.sup.Machine(c.Token)
		testwait.Returns(t, string(c.Token)+"'s machine's decisions in flight to end", m.Wait)
	}
	r.wantSpawned(0, 1)

	if again := r.s.launchUnfinished(context.Background(), refused); len(again) != 0 {
		t.Fatalf("the retry refused %v", again)
	}

	r.wantSpawned(0, 1, n-1)
	r.wantWaitingAt(n-2, 11)
	r.wantNextTurn(12)
}

func TestABootRelaunchRefusedAcrossPassingTurnsKeepsTheOwedOrder(t *testing.T) {
	t.Parallel()
	const n = 4
	store := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, n, store)
	store.refuse = map[claim.Token]bool{}
	for _, c := range r.claims {
		store.refuse[c.Token] = true
	}

	refused := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims)))
	if len(refused) != n {
		t.Fatalf("the relaunch refused %v, want all %d claims", refused, n)
	}
	r.clock.advance(testWakeInterval + testWakeInterval/2)

	if again := r.s.launchUnfinished(context.Background(), refused); len(again) != 0 {
		t.Fatalf("the retry refused %v", again)
	}

	r.wantSpawned()
	for i := n - 1; i >= 0; i-- {
		r.wantWaitingAt(i, n+1-i)
	}
	r.wantNextTurn(n + 2)
}

func TestABootRelaunchRefusedAtEverySweepTakesOneTurn(t *testing.T) {
	t.Parallel()
	store := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, 1, store)
	token := r.claims[0].Token
	refuse := func() {
		store.mu.Lock()
		store.refuse = map[claim.Token]bool{token: true}
		store.mu.Unlock()
	}
	refuse()
	waiting := r.s.launchUnfinished(context.Background(), waitingLaunches(unfinishedOf(r.claims)))
	kept := waiting[token]
	if len(waiting) != 1 || kept == nil {
		t.Fatalf("the boot refused %v, want %s alone, holding the place the boot took for it", waiting, token)
	}
	if _, out := kept.Let(); !out {
		t.Fatalf("the place the boot took for %s waits, want it let out at its join by the fresh pacer", token)
	}
	for range 3 {
		r.clock.advance(time.Minute)
		refuse()
		if waiting = r.s.launchUnfinished(context.Background(), waiting); len(waiting) != 1 || waiting[token] != kept {
			t.Fatalf("the sweep's retry refused %v, want %s again, holding the one place the boot took for it", waiting, token)
		}
	}

	r.wantSpawned()
}

func unfinishedOf(claims []supervise.Claim) []claim.Token {
	tokens := make([]claim.Token, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}
