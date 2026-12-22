package daemon

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// releaseRefusingStore refuses, once for each of its claims, the write that releases that claim's
// uncertain launch (the claim written queued), as a store whose server refuses the row at the
// boot's release (a CHECK it breaks, which fault.ClaimWrite refuses) and
// takes it at the sweep that retries it.
type releaseRefusingStore struct {
	*outboxClaimStore
	mu     sync.Mutex
	refuse map[claim.Token]bool
}

func (s *releaseRefusingStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	s.mu.Lock()
	refuse := c.State == supervise.StateQueued && s.refuse[c.Token]
	delete(s.refuse, c.Token)
	s.mu.Unlock()
	if refuse {
		return false, &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
			Severity: "ERROR", ConstraintName: "claims_state_check"}
	}
	return s.outboxClaimStore.PutClaim(ctx, c)
}

// bootRigProbe is the rig's probe interval, which is also the window after a refused claim write
// whose row was read again in which no claim write of that claim reaches the store (supervise's
// withheld). It is shorter than a turn of the pacing, so a row that retries a refused release past
// it at once moves the clock by less than a turn, and shorter than each retry a row makes after a
// turn or more, as the orphan sweep's minute is longer than the shipped probe interval's 30
// seconds.
const bootRigProbe = testWakeInterval / 2

// bootRig is a boot's supervisor over n claims a previous daemon left launching with no process,
// each holding a task, handed back newest-owed first, whose launches one pacer paces over one
// limiter at the shipped pace, with no jitter, on a clock the test moves. Each of restored is
// restored beside them, after them in claims.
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

// newBootRigEdited is newBootRig with edit, when not nil, changing its n unfinished launches before
// the boot restores them.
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
			LaunchFrom: supervise.LaunchFrom{Origin: "automatic"},
			Pending:    &supervise.Delivery{ID: fmt.Sprintf("row-%d", i+1), Task: "test the change", QueuedAt: r.start.Add(-time.Duration(i+1) * time.Minute)}})
	}
	if edit != nil {
		edit(r.claims)
	}
	r.claims = append(r.claims, restored...)
	// The store holds each claim and its delivery as the boot reads them back, so a machine that
	// reads its row again after a refused write (supervise's settleRefusal) finds the task it holds.
	for _, c := range r.claims {
		if _, err := store.PutClaim(context.Background(), supervise.StoredClaim(c)); err != nil {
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

// wantSpawned is the runtime having been asked to launch each of claims[i] for i in want once, and
// no other claim at all.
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

// wantWaitingAt is claims[i]'s wake waiting for the turn k intervals after the rig's start.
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

// wantNextTurn is the next place anyone joins in the second queue now waiting for the turn k
// intervals after the rig's start: each relaunch holds one place, and none took a second at its
// gate. A waiting place draws no token, so this reads the estimate of a probe place, which it
// gives up again, where it once read the limiter's next reservation.
func (r *bootRig) wantNextTurn(k int) {
	r.t.Helper()
	probe := r.pacer.Join(wakepace.Second)
	defer probe.Leave()
	if next, want := probe.Estimate(), r.start.Add(time.Duration(k)*testWakeInterval); !next.Equal(want) {
		r.t.Fatalf("the next place is due at %s, want %s", next, want)
	}
}

// A restart puts every launch the previous daemon left waiting in the wake pacing back in it, and
// the queue it rebuilds keeps the order the previous daemon was draining: the claim whose work
// has waited longest is let out first, and each after it in the order its work was owed, whatever
// order the store hands the claims back in. Reserved in whatever order the boot's relaunches
// happened to reach the gate, a claim that had waited most of an hour went back to a random place
// in a queue of hundreds at each restart, twice on 2026-11-23 (dispatch://INFRA-5482).
func TestABootRelaunchesUnfinishedLaunchesInTheOrderTheirWorkWasOwed(t *testing.T) {
	t.Parallel()
	const n = 6
	r := newBootRig(t, n, &outboxClaimStore{})

	if refused := r.s.launchUnfinished(context.Background(), unfinishedOf(r.claims)); len(refused) != 0 {
		t.Fatalf("the relaunch refused %v", refused)
	}

	// The claim owed longest, the last the store handed back, takes the one wake the pacing lets
	// out at once, and each other waits one turn after the claim owed before it.
	r.wantSpawned(n - 1)
	for i := n - 2; i >= 0; i-- {
		r.wantWaitingAt(i, n-1-i)
	}
	r.wantNextTurn(n)
}

// The boot's relaunch launches nothing for a claim whose step's role or model the deployment no
// longer defines: before it takes any place it asks the workflow of each launch
// (supervision.lostLaunch, workflowRuntime.handLostLaunch), which hands that step's start to its
// core's refusal, and posts no spawn for a claim it answers lost; every other claim relaunches as
// before. Of two unfinished launches, the one owed longest is lost: it is not launched, and the
// other takes the first turn and launches at once. The workflow is asked of both, with each claim's
// issue and role. The lost claim stays queued with the boot's relaunch owed ended
// (supervise.Machine.ForgoBootRelaunch), in memory and in the store, since no relaunch of it comes;
// the claim that waits for its turn keeps its own owed. The control is the same boot with no claim
// lost, where the one owed longest takes that turn instead. That the refusal is told once whichever
// of this ask and the workflow's own boot comes first is the workflow's
// (TestABootRelaunchOfALostModelIsRefusedOnceWhicheverComesFirst).
//
// The fault it catches is a relaunch that asks nothing (skipLostLaunches answering its launches
// whole, agents-b-red-tip-lost-launch-daemon.patch), which launches the lost claim, and one that
// leaves the lost claim's relaunch owed (agents-b-red-handback-relaunch-owed-kept.patch), under
// which the workflow's start of the queued owners passes the claim over to a relaunch that never
// comes.
func TestABootRelaunchesNothingForAClaimOfALostRoleOrModel(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{true, false} {
		name := "the claim owed longest is lost"
		if !lost {
			name = "control: no claim is lost"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &outboxClaimStore{}
			r := newBootRig(t, 2, store)
			asked := map[claim.Token]string{}
			r.s.lostLaunch = func(_ context.Context, issue string, role claim.Role, token claim.Token) (bool, error) {
				asked[token] = issue + "/" + string(role)
				return lost && token == r.claims[1].Token, nil
			}

			if refused := r.s.launchUnfinished(context.Background(), unfinishedOf(r.claims)); len(refused) != 0 {
				t.Fatalf("the relaunch refused %v", refused)
			}

			for _, c := range r.claims {
				if got, want := asked[c.Token], c.Issue+"/"+string(c.Role); got != want {
					t.Fatalf("the workflow was asked of %s as %q, want %q", c.Token, got, want)
				}
			}
			if lost {
				r.wantSpawned(0)
				m, _ := r.sup.Machine(r.claims[1].Token)
				store.mu.Lock()
				stored := store.claims[r.claims[1].Token]
				store.mu.Unlock()
				if m.BootRelaunchOwed() || m.View().Claim.State != supervise.StateQueued || !stored.RelaunchOwedAt.IsZero() {
					t.Fatalf("the lost claim %s is %s with the boot's relaunch owed %t (the store's mark %v), want it queued with none owed: no relaunch of it comes",
						r.claims[1].Token, m.View().Claim.State, m.BootRelaunchOwed(), stored.RelaunchOwedAt)
				}
				return
			}
			r.wantSpawned(1)
			r.wantWaitingAt(0, 1)
			if m, _ := r.sup.Machine(r.claims[0].Token); !m.BootRelaunchOwed() {
				t.Fatalf("the claim %s waiting for its turn owes no boot relaunch, want it owed until its launch", r.claims[0].Token)
			}
		})
	}
}

// A restart relaunches the charged deaths the previous daemon recorded ahead of the launches it
// left unfinished, whatever their claims' work was owed: the relaunch of a role whose own process
// died waits in the pacing's first queue (supervise.WakeQueue, dispatch://INFRA-5682 R2), and the
// boot's pass places the first queue before the second, so the death takes the first turn the
// pass hands out and the unfinished launches follow in the order their work was owed. Before R2
// the boot placed both in one owed order, and a death owed after an unfinished launch waited
// behind it; this test held that order, and holds the new one. Another launch of the restarted
// daemon has taken the fresh bucket's one turn already, so every relaunch of the pass waits at
// its place, and the order reads off those places, as the budgets the replay leaves read off a
// relaunch that has not run.
func TestABootRelaunchesRecordedDeathsAheadOfTheUnfinishedLaunches(t *testing.T) {
	t.Parallel()
	const n = 4
	// Owed two and a half minutes before the rig starts, which is microseconds after now: after
	// the unfinished launches owed four and three minutes before it, ahead of those owed two and
	// one. The first queue puts it ahead of all four.
	r := newBootRig(t, n, &outboxClaimStore{}, recordedDeathOwed(t, time.Now().UTC().Add(-150*time.Second)))
	dead := n
	if _, out := r.pacer.Join(wakepace.Second).Let(); !out {
		t.Fatal("the fresh pacer's first place waits, want it let out at its join")
	}

	if refused := r.s.launchUnfinished(context.Background(), unfinishedOf(r.claims[:n]), r.claims[dead].Token); len(refused) != 0 {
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

// recordedDeathOwed is a claim the previous daemon left working over a process it found dead, the
// death charged and its relaunch lost with that daemon's memory, holding the task it was working,
// queued to it at owed.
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

// A claim that holds only the daemon's own notice of its relaunch (queueRelaunch) owes no work, so
// it goes behind every claim owed a task, however long ago its notice was queued: the notice is
// the daemon's sentence of what the last process ended, not work a person waits on.
func TestABootRelaunchOfAClaimHoldingOnlyItsRelaunchNoticeGoesBehindOwedWork(t *testing.T) {
	t.Parallel()
	const n = 4
	r := newBootRigEdited(t, n, &outboxClaimStore{}, func(claims []supervise.Claim) {
		claims[n-1].Pending.ID = "relaunch:the-last-process-ended"
	})

	if refused := r.s.launchUnfinished(context.Background(), unfinishedOf(r.claims)); len(refused) != 0 {
		t.Fatalf("the relaunch refused %v", refused)
	}

	r.wantSpawned(n - 2)
	r.wantWaitingAt(n-3, 1)
	r.wantWaitingAt(n-4, 2)
	r.wantWaitingAt(n-1, 3)
}

// A claim whose release the store refuses at the boot is left to its own machine: the read of its
// row after the refused write finds a launch no process carries and makes that launch at the probe
// interval, paced, since the boot has reconciled before any release (supervise's rebuild,
// Deps.BootReconciled). The sweep that retries the release finds that launch waiting and leaves
// the claim to it (supervise.Machine.ReleaseUnfinishedLaunch, launchMet). Every claim is launched
// once: the ones the boot released at their turns, the refused one at its machine's own turn.
func TestABootRelaunchWhoseReleaseIsRefusedIsLeftToItsMachine(t *testing.T) {
	t.Parallel()
	const n = 4
	store := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, n, store)
	third := r.claims[1].Token
	store.refuse = map[claim.Token]bool{third: true}

	refused := r.s.launchUnfinished(context.Background(), unfinishedOf(r.claims))
	if len(refused) != 1 || refused[0] != third {
		t.Fatalf("the relaunch refused %v, want only %s", refused, third)
	}
	r.wantSpawned(n - 1)

	// The sweep's retry comes once the window after the refusal is over (bootRigProbe), when the
	// claim's own launch has joined the pacing.
	r.clock.advance(bootRigProbe)
	m, _ := r.sup.Machine(third)
	m.Wait()
	if again := r.s.launchUnfinished(context.Background(), refused); len(again) != 0 {
		t.Fatalf("the retry refused %v, want the claim left to its machine", again)
	}
	if held := m.View().WakeWaiting; held == nil || held.Kind != supervise.WakeLaunch {
		t.Fatalf("after the sweep's retry %s holds wake %+v, want its own launch waiting in the pacing", third, held)
	}
	r.wantSpawned(n - 1)
	r.passTurns(10)
	r.wantSpawned(0, 1, 2, 3)
}

// A refused release does not take a turn from a later wake. The machine retries the refused
// release's launch in its own place; a boot place reserved for it would have no wake bound to it.
func TestARefusedBootReleaseDoesNotSpendALaterWakesTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, 3, store)
	youngest := r.claims[0].Token
	store.refuse = map[claim.Token]bool{youngest: true}

	refused := r.s.launchUnfinished(ctx, unfinishedOf(r.claims))
	if len(refused) != 1 || refused[0] != youngest {
		t.Fatalf("the relaunch refused %v, want only %s", refused, youngest)
	}
	r.wantSpawned(2)

	// Queue another machine's wake after the boot pass but before the refused claim's probe.
	r.clock.advance(bootRigProbe / 2)
	const issue = "LEGION-4"
	project := r.claims[0].Project
	token, err := claim.NewToken(project, issue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	later := supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleTester,
		State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion()}
	m, created, err := createPinnedForTest(t, r.sup, ctx, later, "")
	if err != nil || !created {
		t.Fatalf("create the later claim: created %t, error %v", created, err)
	}
	r.claims = append(r.claims, later)
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token, From: supervise.AutomaticLaunch()}); err != nil {
		t.Fatalf("queue the later wake: %v", err)
	}
	r.wantSpawned(2)

	r.clock.advanceTo(r.start.Add(bootRigProbe))
	r.clock.advanceTo(r.start.Add(testWakeInterval))
	r.wantSpawned(2, 1)
	// No orphan sweep has retried the release yet. Both successful boot releases have run,
	// so the next turn is the later wake's, not an empty place of the boot.
	r.passTurns(1)
	if got := len(launchesOf(r.rt, token)); got != 1 {
		t.Fatalf("the later wake made %d starts at its turn before the orphan sweep, want 1", got)
	}
	r.wantSpawned(2, 1, 3)

	if again := r.s.launchUnfinished(ctx, refused); len(again) != 0 {
		t.Fatalf("the sweep retry refused %v, want the claim left to its machine", again)
	}
	r.passTurns(1)
	r.wantSpawned(2, 1, 3, 0)
}

// The store refusing every release at the boot leaves every claim to its own machine, as one
// refused release does: each machine makes its claim's launch at the probe interval, paced, the
// sweep's retry leaves all of them to their machines, and each claim is launched once.
func TestABootRelaunchWhoseEveryReleaseIsRefusedLaunchesEachClaimOnce(t *testing.T) {
	t.Parallel()
	const n = 4
	store := &releaseRefusingStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, n, store)
	store.refuse = map[claim.Token]bool{}
	for _, c := range r.claims {
		store.refuse[c.Token] = true
	}

	refused := r.s.launchUnfinished(context.Background(), unfinishedOf(r.claims))
	if len(refused) != n {
		t.Fatalf("the relaunch refused %v, want all %d claims", refused, n)
	}
	r.wantSpawned()
	r.clock.advance(bootRigProbe)
	for _, c := range r.claims {
		m, _ := r.sup.Machine(c.Token)
		m.Wait()
	}
	if again := r.s.launchUnfinished(context.Background(), refused); len(again) != 0 {
		t.Fatalf("the retry refused %v, want every claim left to its machine", again)
	}
	r.passTurns(10)
	r.wantSpawned(0, 1, 2, 3)
}

// passTurns moves the clock on turns of the pacing, a turn at a time, as a clock that moves on its
// own does: the pacer reads the clock at each turn, and a turn fired many intervals late would find
// the bucket refilled and let out only the turns the refill holds. It waits for every claim's
// decisions after.
func (r *bootRig) passTurns(turns int) {
	r.t.Helper()
	for range turns {
		r.clock.advance(testWakeInterval)
	}
	for _, c := range r.claims {
		m, _ := r.sup.Machine(c.Token)
		m.Wait()
	}
}

// unfinishedOf is the tokens of claims, in the order the store handed them back.
func unfinishedOf(claims []supervise.Claim) []claim.Token {
	tokens := make([]claim.Token, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}
