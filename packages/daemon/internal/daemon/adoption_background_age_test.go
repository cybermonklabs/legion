package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// adoptionStalls is every notice of an adoption hold the daemon's supervisor asked to write
// (supervise.Deps.AdoptionBackgroundStalled), in order. It records what the machine decided to
// tell, which the outbox would then write once for each identity (plan.adoptionBackgroundStalled).
type adoptionStalls struct {
	mu     sync.Mutex
	stalls []supervise.AdoptionBackgroundStall
}

func (s *adoptionStalls) tell(_ context.Context, _ supervise.Claim, stall supervise.AdoptionBackgroundStall) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stalls = append(s.stalls, stall)
	return true, nil
}

func (s *adoptionStalls) told() []supervise.AdoptionBackgroundStall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]supervise.AdoptionBackgroundStall(nil), s.stalls...)
}

// adoptionBackgroundBound is the age at which a hold of a phase task's adoption is told to the
// issue's architect (worker_background_hours, config.Config.WorkerBackground): the shipped
// default.
const adoptionBackgroundBound = 4 * time.Hour

// An implementer whose session reports its job running at the end of every turn, a turn every ten
// minutes, holds the tester's phase task for as long as the job runs (claimBackgroundWork), and
// the hold is told to the architect once the job has run for worker_background_hours, counted from
// the first report of the stretch that has said the job runs at every report since (the store's
// activity_background_since). One deployment's implementer reported every 10 to 25 minutes for
// hours and its architect was never told: the hold's age was read from the newest report, which
// was never more than 25 minutes old. The reports go through the store's own call, as the activity
// route writes them (store.Store.PutClaimActivity), and the hold reads them back as the daemon
// does (adoptingAsTheDaemonDoes).
//
// The daemon restarts two hours in, and the clock goes on from the first report: the stretch's
// start is stored, not kept in the daemon's memory.
//
// The control is the same reports with the job ending two hours in: the session says nothing
// runs, and a minute later reports a new job running, before anything wakes the tester. That
// report begins a stretch of its own, so nothing is told at the first report plus the bound, and
// the architect is told once the new job has run for the bound, of the new stretch.
func TestAnAdoptionHeldByAJobReportedEveryTurnIsToldAtTheBound(t *testing.T) {
	t.Parallel()
	const every = 10 * time.Minute
	for _, tc := range []struct {
		name string
		// restarts is how long after the first report the daemon restarts, zero for never.
		restarts time.Duration
		// stops is how long after the first report the job ends and a new one begins, zero for
		// never.
		stops time.Duration
	}{
		{name: "a job reported running at every turn's end, across a daemon restart", restarts: 2 * time.Hour},
		{name: "a job that ends and a new one that begins", stops: 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stalls := &adoptionStalls{}
			rig := newWiredFleetRig(t, func(sup *supervisor) {
				adoptingAsTheDaemonDoes(sup)
				sup.deps.AdoptionBackgroundLimit = adoptionBackgroundBound
				sup.deps.AdoptionBackgroundStalled = stalls.tell
			}, fleetIssue{key: fleetIssueA, phase: phase.Testing, pod: fleetPodA,
				roles: []claim.Role{claim.RoleImplementer, claim.RoleTester}})
			implementer, tester := rig.token(fleetIssueA, claim.RoleImplementer), rig.token(fleetIssueA, claim.RoleTester)
			report := func(running bool) time.Time {
				t.Helper()
				at := rig.clock.Now().UTC()
				activity := claim.SessionActivity{At: at}
				if running {
					activity.BackgroundWork = claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}
				}
				generation := rig.claimOf(fleetIssueA, claim.RoleImplementer).Generation
				if known, err := rig.sup.store.PutClaimActivity(rig.ctx, implementer, generation, activity); err != nil || !known {
					t.Fatalf("the implementer's report at %s: known %t, %v", at, known, err)
				}
				return at
			}
			// turn is one turn of the implementer's agent that no task started, as the job's own
			// result or an Envoy message starts one, two minutes long, and the report its end sends.
			turn := func(running bool) time.Time {
				t.Helper()
				rig.handle(fleetIssueA, claim.RoleImplementer, supervise.StreamTurnStart{Claim: implementer})
				rig.clock.advance(2 * time.Minute)
				rig.handle(fleetIssueA, claim.RoleImplementer, supervise.StreamTurnEnd{Claim: implementer})
				return report(running)
			}
			// wake decides the tester's held task again, as the end of another claim's turn does
			// (wakeIssue).
			wake := func() {
				t.Helper()
				rig.handle(fleetIssueA, claim.RoleTester, supervise.IssueTurnEnded{Claim: tester})
				rig.sent(fleetIssueA, claim.RoleTester)
			}
			held := func(when string) {
				t.Helper()
				if prompts := rig.prompts(fleetIssueA, claim.RoleTester); len(prompts) != 0 {
					t.Fatalf("the tester was prompted %+v %s, want its task held while the implementer's job runs", prompts, when)
				}
				if made := adoptionsOf(rig.rt, tester); len(made) != 0 {
					t.Fatalf("the tester adopted the working copy as %v %s, want nothing adopted while the implementer's job runs", made, when)
				}
			}

			first := turn(true)
			since := first
			rig.handle(fleetIssueA, claim.RoleTester, supervise.RequestDeliver{Claim: tester, Task: "test the branch",
				ID: "outbox:2", Phase: phase.Testing, Generation: 1})
			rig.sent(fleetIssueA, claim.RoleTester)
			held("once its task came")

			restarted, stopped := false, false
			// quietPastFirst is whether a decision past the first report plus the bound told
			// nothing, which the control holds to: its job ended and a new stretch began.
			quietPastFirst := false
			for decisions := 0; decisions < 3; {
				rig.clock.advance(every - 2*time.Minute)
				elapsed := rig.clock.Now().Sub(first)
				if tc.restarts > 0 && !restarted && elapsed >= tc.restarts {
					restarted = true
					rig = rig.restart()
				}
				if tc.stops > 0 && !stopped && elapsed >= tc.stops {
					stopped = true
					turn(false)
					rig.clock.advance(time.Minute)
					since = report(true)
				} else {
					turn(true)
				}
				wake()
				held("while its job runs")

				now, told := rig.clock.Now(), stalls.told()
				if now.Sub(since) < adoptionBackgroundBound {
					if len(told) != 0 {
						t.Fatalf("at %s the hold was told %+v, want nothing: the stretch that began at %s has run %s, under the %s bound",
							now, told, since, now.Sub(since), adoptionBackgroundBound)
					}
					quietPastFirst = quietPastFirst || now.Sub(first) >= adoptionBackgroundBound
					continue
				}
				if len(told) != 1 {
					t.Fatalf("at %s the hold was told %d times (%+v), want once: the stretch that began at %s has run %s, at or past the %s bound",
						now, len(told), told, since, now.Sub(since), adoptionBackgroundBound)
				}
				got := told[0]
				if got.Turn || got.Holder != implementer || got.DeliveryID != "outbox:2" || got.Phase != phase.Testing || !got.Since.Equal(since) {
					t.Fatalf("the notice is %+v, want the implementer's background hold of the tester's outbox:2 in testing, its stretch begun at %s",
						got, since)
				}
				decisions++
			}
			if tc.stops > 0 && !quietPastFirst {
				t.Fatalf("no decision at or past %s, the first report plus the bound, found the new stretch under its own bound", first.Add(adoptionBackgroundBound))
			}
		})
	}
}
