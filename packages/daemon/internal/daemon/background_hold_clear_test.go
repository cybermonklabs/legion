package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// runs stores a report of token's launch, read now, that background work runs, as the activity
// route stores one, and answers that launch.
func (r *backgroundRig) runs(token claim.Token, m *supervise.Machine) uint64 {
	r.t.Helper()
	launch := m.Claim().Generation
	r.reports.put(token, launch, supervise.ActivityReport{At: r.clock.Now(), Background: true, Kinds: []string{"async-job"}})
	return launch
}

// clear is the activity route taking a report of holder's launch generation that no background
// work runs: the daemon's clock read as the report arrives (received), the report its session
// read a second before (reported) stored as the store stores it, and the hook the route then calls
// (supervisor.activityStored). Nothing else is posted, and no claim is woken.
func (r *backgroundRig) clear(holder claim.Token, generation uint64) (reported, received time.Time) {
	r.t.Helper()
	r.clock.advance(time.Minute)
	reported = r.clock.Now()
	r.clock.advance(time.Second)
	received = r.clock.Now()
	r.reports.put(holder, generation, supervise.ActivityReport{At: reported})
	r.sup.activityStored(r.ctx, holder, generation, received)
	return reported, received
}

// deliver hands token's machine its phase task of ph, as the outbox's start row does, and waits
// for the send it may start.
func (r *backgroundRig) deliver(token claim.Token, m *supervise.Machine, ph phase.Phase) {
	r.t.Helper()
	if err := m.Handle(r.ctx, supervise.RequestDeliver{Claim: token, Task: "the " + string(ph) + " task",
		ID: "outbox:" + string(ph), Phase: ph, Generation: 1}); err != nil {
		r.t.Fatalf("deliver %s's task: %v", token, err)
	}
	m.Wait()
}

// suspend is the outbox's suspend (SuspendedByDaemon) or release (SuspendedByReleased) of token's
// claim: a direct Machine.Handle, as the outbox's rows make it.
func (r *backgroundRig) suspend(token claim.Token, m *supervise.Machine, by supervise.SuspendSource) {
	r.t.Helper()
	if err := m.Handle(r.ctx, supervise.RequestSuspend{Claim: token, Reason: "the outbox stops the claim", By: by}); err != nil {
		r.t.Fatalf("suspend %s by %s: %v", token, by, err)
	}
	m.Wait()
}

// steplessSupervisor is the rig's supervisor as the operator routes reach it. The rig's supervisor
// holds no store, so it keeps no step records, and every claim answers the zero record, as a claim
// that has taken no step does.
type steplessSupervisor struct{ *supervisor }

func (steplessSupervisor) Step(context.Context, claim.Token) (supervise.StepRecord, error) {
	return supervise.StepRecord{}, nil
}

const backgroundOperatorToken = "operator-bearer-for-the-background-rig"

// operatorStop is `legion claims stop` of token: the operator route's own HTTP call
// (api/operator.go), with its bearer, which hands the claim's machine its stop.
func (r *backgroundRig) operatorStop(token claim.Token) {
	r.t.Helper()
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: steplessSupervisor{r.sup}, Project: "legion", OperatorToken: backgroundOperatorToken, Log: quietLogger(),
	}).Handler
	req := httptest.NewRequest(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil)
	req.Header.Set("Authorization", "Bearer "+backgroundOperatorToken)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		r.t.Fatalf("the operator's stop of %s = %d, want 200; body %s", token, recorder.Code, recorder.Body)
	}
}

// recorded is the background hold token's pending task holds in the store, nil for none.
func (r *backgroundRig) recorded(token claim.Token) *supervise.BackgroundHold {
	r.t.Helper()
	c, found, err := r.claims.outboxClaimStore.ReadClaim(r.ctx, token)
	if err != nil || !found || c.Pending == nil {
		r.t.Fatalf("the store holds %s found %t with task %+v (error %v), want its pending task", token, found, c.Pending, err)
	}
	return c.Pending.BackgroundHold
}

// clearedFor is every claim a feed handed a BackgroundHoldCleared naming holder's launch
// generation after mark, sorted: the claims that end made decide.
func (r *backgroundRig) clearedFor(mark int, holder claim.Token, generation uint64) []claim.Token {
	var decided []claim.Token
	for _, fed := range r.fedSince(mark) {
		if ev, ok := fed.ev.(supervise.BackgroundHoldCleared); ok && ev.Holder == holder && ev.HolderGeneration == generation {
			decided = append(decided, fed.claim)
		}
	}
	slices.Sort(decided)
	return decided
}

// wantDecided holds a hold's end to the claims it made decide (clearedFor), in any order.
func (r *backgroundRig) wantDecided(mark int, holder claim.Token, generation uint64, want ...claim.Token) {
	r.t.Helper()
	sorted := slices.Sorted(slices.Values(want))
	if got := r.clearedFor(mark, holder, generation); !slices.Equal(got, sorted) {
		r.t.Fatalf("the end of %s's launch %d made %v decide, want %v", holder, generation, got, sorted)
	}
}

// loggedTokens is a JSON line's list of claims.
func loggedTokens(t *testing.T, value any) []claim.Token {
	t.Helper()
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("logged %#v, want a list of claims", value)
	}
	tokens := make([]claim.Token, 0, len(list))
	for _, item := range list {
		token, ok := item.(string)
		if !ok {
			t.Fatalf("logged %#v in a list of claims", item)
		}
		tokens = append(tokens, claim.Token(token))
	}
	return tokens
}

// loggedTime is a JSON line's time at key.
func loggedTime(t *testing.T, line map[string]any, key string) time.Time {
	t.Helper()
	text, _ := line[key].(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("the line's %s is %#v: %v", key, line[key], err)
	}
	return at
}

// wantLines holds the supervisor's log to the lines of msg naming holder's launch generation: one
// that names decide, in the order the claims were supervised, or none where decide is empty. It
// answers the one line.
func (r *backgroundRig) wantLines(msg string, holder claim.Token, generation uint64, decide ...claim.Token) map[string]any {
	r.t.Helper()
	var lines []map[string]any
	for _, line := range linesOf(r.t, r.logs, msg) {
		if line["holder"] == string(holder) && line["generation"] == float64(generation) {
			lines = append(lines, line)
		}
	}
	if len(decide) == 0 {
		if len(lines) != 0 {
			r.t.Fatalf("the end of %s's launch %d made no claim decide, and logged %v", holder, generation, lines)
		}
		return nil
	}
	if len(lines) != 1 {
		r.t.Fatalf("lines %q of %s's launch %d: %v, want one", msg, holder, generation, lines)
	}
	if got := loggedTokens(r.t, lines[0]["decide"]); !slices.Equal(got, decide) {
		r.t.Fatalf("the line names %v to decide, want %v", got, decide)
	}
	return lines[0]
}

// wantClearLine is wantLines for the clearing report's line, which also dates the report's own
// reading and its receipt on the daemon's clock.
func (r *backgroundRig) wantClearLine(holder claim.Token, generation uint64, reported, received time.Time, decide ...claim.Token) {
	r.t.Helper()
	line := r.wantLines(backgroundHoldClearedLine, holder, generation, decide...)
	if line == nil {
		return
	}
	if got := loggedTime(r.t, line, "reported"); !got.Equal(reported) {
		r.t.Fatalf("the line's reported = %s, want the report's own reading %s", got, reported)
	}
	if got := loggedTime(r.t, line, "received"); !got.Equal(received) {
		r.t.Fatalf("the line's received = %s, want the daemon's receipt %s", got, received)
	}
}

// R3's class: a stored report that no background work runs makes every claim whose recorded hold
// its launch made decide its task, and no other claim. Each member and each non-member of that
// set has a row; a restart between the hold and the clear has its own test
// (TestAClearAfterARestartStillReachesTheHeldClaim). The clear is the route's store and the hook
// it calls, with no wake between it and what is read; the claims are supervised in the order
// implementer, tester, then the third a row readies. A third claim whose task a hold is to hold
// is a planner: a reviewer's task adopts no working copy (supervise's adopts), so no hold holds it.
func TestAClearingReportPostsADecisionToEveryClaimItsHoldHeld(t *testing.T) {
	t.Parallel()
	t.Run("the tester's report held the implementer's task: the implementer decides", func(t *testing.T) {
		t.Parallel()
		r := newBackgroundRig(t)
		reviewer, _ := r.ready(claim.RoleReviewer, fake.NewConn())
		launch := r.runs(r.tester, r.waiting)
		r.deliver(r.implementer, r.writing, phase.Implementing)
		if hold := r.recorded(r.implementer); hold == nil || hold.Holder != r.tester {
			t.Fatalf("the implementer's task records %+v, want the tester's hold", hold)
		}
		mark := r.fedCount()
		reported, received := r.clear(r.tester, launch)
		r.settle(r.implementer, r.tester, reviewer)
		r.wantDecided(mark, r.tester, launch, r.implementer)
		r.wantClearLine(r.tester, launch, reported, received, r.implementer)
		if hold := r.recorded(r.implementer); hold != nil {
			t.Fatalf("the implementer's task still records %+v", hold)
		}
	})
	t.Run("the implementer's report held its own task and the tester's: both decide", func(t *testing.T) {
		t.Parallel()
		r := newBackgroundRig(t)
		reviewer, _ := r.ready(claim.RoleReviewer, fake.NewConn())
		launch := r.runs(r.implementer, r.writing)
		r.deliver(r.implementer, r.writing, phase.Implementing)
		r.deliverTesterTask()
		for _, token := range []claim.Token{r.implementer, r.tester} {
			if hold := r.recorded(token); hold == nil || hold.Holder != r.implementer {
				t.Fatalf("%s's task records %+v, want the implementer's hold", token, hold)
			}
		}
		mark := r.fedCount()
		reported, received := r.clear(r.implementer, launch)
		r.settle(r.implementer, r.tester, reviewer)
		r.wantDecided(mark, r.implementer, launch, r.implementer, r.tester)
		r.wantClearLine(r.implementer, launch, reported, received, r.implementer, r.tester)
		for _, token := range []claim.Token{r.implementer, r.tester} {
			if hold := r.recorded(token); hold != nil {
				t.Fatalf("%s's task still records %+v", token, hold)
			}
		}
	})
	t.Run("two held roles, one holder: both decide", func(t *testing.T) {
		t.Parallel()
		r := newBackgroundRig(t)
		planner, planning := r.ready(claim.RolePlanner, fake.NewConn())
		launch := r.runs(r.implementer, r.writing)
		r.deliverTesterTask()
		r.deliver(planner, planning, phase.Planning)
		mark := r.fedCount()
		reported, received := r.clear(r.implementer, launch)
		r.settle(r.implementer, r.tester, planner)
		r.wantDecided(mark, r.implementer, launch, r.tester, planner)
		r.wantClearLine(r.implementer, launch, reported, received, r.tester, planner)
		for _, token := range []claim.Token{r.tester, planner} {
			if hold := r.recorded(token); hold != nil {
				t.Fatalf("%s's task still records %+v", token, hold)
			}
		}
	})
	t.Run("a claim whose task names another holder does not decide", func(t *testing.T) {
		t.Parallel()
		r := newBackgroundRig(t)
		planner, planning := r.ready(claim.RolePlanner, fake.NewConn())
		testerLaunch := r.runs(r.tester, r.waiting)
		r.deliver(r.implementer, r.writing, phase.Implementing)
		// The implementer's work runs too now, and is read first: the planner's task records it.
		r.runs(r.implementer, r.writing)
		r.deliver(planner, planning, phase.Planning)
		if hold := r.recorded(r.implementer); hold == nil || hold.Holder != r.tester {
			t.Fatalf("the implementer's task records %+v, want the tester's hold", hold)
		}
		other := r.recorded(planner)
		if other == nil || other.Holder != r.implementer {
			t.Fatalf("the planner's task records %+v, want the implementer's hold", other)
		}
		mark := r.fedCount()
		reported, received := r.clear(r.tester, testerLaunch)
		r.settle(r.implementer, r.tester, planner)
		r.wantDecided(mark, r.tester, testerLaunch, r.implementer)
		r.wantClearLine(r.tester, testerLaunch, reported, received, r.implementer)
		if hold := r.recorded(planner); hold == nil || hold.Episode != other.Episode {
			t.Fatalf("the planner's task records %+v, want its hold of another holder untouched (%+v)", hold, other)
		}
		// The implementer's own work still runs, so its task's hold is its own now.
		if hold := r.recorded(r.implementer); hold == nil || hold.Holder != r.implementer {
			t.Fatalf("the implementer's task records %+v, want its own running work's hold", hold)
		}
	})
	t.Run("a claim with no hold does not decide", func(t *testing.T) {
		t.Parallel()
		r := newBackgroundRig(t)
		reviewer, _ := r.ready(claim.RoleReviewer, fake.NewConn())
		launch := r.runs(r.implementer, r.writing)
		r.deliverTesterTask()
		mark := r.fedCount()
		reported, received := r.clear(r.implementer, launch)
		r.settle(r.implementer, r.tester, reviewer)
		r.wantDecided(mark, r.implementer, launch, r.tester)
		r.wantClearLine(r.implementer, launch, reported, received, r.tester)
		if fed := r.fedSince(mark); slices.ContainsFunc(fed, func(f fedEvent) bool { return f.claim == reviewer || f.claim == r.implementer }) {
			t.Fatalf("claims with no hold were handed %+v", fed)
		}
	})
	t.Run("a clearing report older than the stored running report: nobody decides, the hold stands", func(t *testing.T) {
		t.Parallel()
		r := newBackgroundRig(t)
		reviewer, _ := r.ready(claim.RoleReviewer, fake.NewConn())
		r.clock.advance(time.Minute)
		launch := r.runs(r.implementer, r.writing)
		running := r.clock.Now()
		r.deliverTesterTask()
		before := r.recorded(r.tester)
		mark := r.fedCount()
		// A reading from before the running one lands late: the store keeps the running one, and
		// answers the write known all the same, so the route calls its hook.
		r.clock.advance(time.Second)
		r.reports.put(r.implementer, launch, supervise.ActivityReport{At: running.Add(-time.Minute)})
		r.sup.activityStored(r.ctx, r.implementer, launch, r.clock.Now())
		r.settle(r.implementer, r.tester, reviewer)
		r.wantDecided(mark, r.implementer, launch)
		r.wantClearLine(r.implementer, launch, time.Time{}, time.Time{})
		if hold := r.recorded(r.tester); hold == nil || hold.Episode != before.Episode {
			t.Fatalf("the tester's task records %+v, want the standing hold %+v", hold, before)
		}
		r.requireHeld("a late reading of the implementer's job came after the one that it runs")
	})
	t.Run("a hold that names the holder's earlier launch: nobody decides", func(t *testing.T) {
		t.Parallel()
		r := newBackgroundRig(t)
		reviewer, _ := r.ready(claim.RoleReviewer, fake.NewConn())
		first := r.runs(r.implementer, r.writing)
		r.deliverTesterTask()
		// The implementer relaunches, and the tester's read of the hold that end makes it decide
		// fails, so the record keeps naming the launch that ended, for its retry timer.
		r.reports.failReads(errors.New("the activity store does not answer"))
		r.findGone(r.implementer, r.writing, false)
		r.settle(r.implementer, r.tester)
		r.reports.failReads(nil)
		second := r.writing.Claim().Generation
		if hold := r.recorded(r.tester); second == first || hold == nil || hold.HolderGeneration != first {
			t.Fatalf("the implementer runs launch %d and the tester's task records %+v, want a relaunch past %d and the record of %d",
				second, hold, first, first)
		}
		mark := r.fedCount()
		reported, received := r.clear(r.implementer, second)
		r.settle(r.implementer, r.tester, reviewer)
		r.wantDecided(mark, r.implementer, second)
		r.wantClearLine(r.implementer, second, reported, received)
		if hold := r.recorded(r.tester); hold == nil || hold.HolderGeneration != first {
			t.Fatalf("the tester's task records %+v, want the record of launch %d untouched", hold, first)
		}
	})
}

// A stored clearing report sends the task it held with no sweep, timer, wake or turn's end: the
// route's hook posts the held claim the one event, and its decision adopts and sends.
func TestAClearingReportSendsTheHeldTaskWithNoOtherEvent(t *testing.T) {
	t.Parallel()
	r := newBackgroundRig(t)
	launch := r.runs(r.implementer, r.writing)
	r.deliverTesterTask()
	r.requireHeld("the implementer's job still ran")
	if hold := r.recorded(r.tester); hold == nil {
		t.Fatal("the held task records no hold")
	}
	mark := r.fedCount()
	_, received := r.clear(r.implementer, launch)
	r.settle(r.implementer, r.tester)
	r.requireTesterSent("once the implementer's clearing report was stored, with no other event")
	fed := r.fedSince(mark)
	if len(fed) != 1 || fed[0].claim != r.tester {
		t.Fatalf("the feeds handed %+v, want the tester's one event", fed)
	}
	if ev, ok := fed[0].ev.(supervise.BackgroundHoldCleared); !ok || ev.Holder != r.implementer || ev.HolderGeneration != launch || !ev.ReceivedAt.Equal(received) {
		t.Fatalf("the tester was handed %#v, want the clear of the implementer's launch %d received at %s", fed[0].ev, launch, received)
	}
	if hold := r.recorded(r.tester); hold != nil {
		t.Fatalf("the sent task still records %+v", hold)
	}
}

// A daemon restart between the hold and the clear: the restored held claim's record carries the
// holder and its launch, the restore reads it again and finds it standing, and the clear the next
// daemon stores still reaches the held claim.
func TestAClearAfterARestartStillReachesTheHeldClaim(t *testing.T) {
	t.Parallel()
	r := newBackgroundRig(t)
	launch := r.runs(r.implementer, r.writing)
	r.deliverTesterTask()
	before := r.recorded(r.tester)
	r.restart()
	r.settle(r.implementer, r.tester)
	if hold := r.recorded(r.tester); hold == nil || hold.Episode != before.Episode {
		t.Fatalf("after the restart the tester's task records %+v, want the standing episode %+v", hold, before)
	}
	r.requireHeld("the hold stood across the restart")
	mark := r.fedCount()
	reported, received := r.clear(r.implementer, launch)
	r.settle(r.implementer, r.tester)
	r.wantDecided(mark, r.implementer, launch, r.tester)
	r.wantClearLine(r.implementer, launch, reported, received, r.tester)
	r.requireTesterSent("once the restarted daemon stored the implementer's clearing report")
}

// claimWriteRefusal is a claim write the store refuses for good (supervise.SortClaimWriteFailure
// reads a check violation as refused).
func claimWriteRefusal() *pgconn.PgError {
	return &pgconn.PgError{Code: "23514", ConstraintName: "claims_state_check", Severity: "ERROR",
		Message: `new row for relation "claims" violates check constraint "claims_state_check"`}
}

// A holder's launch stops counting with no clearing report, at its own machine's accepted publish,
// whichever production caller's direct Machine.Handle made it: the outbox's suspend and release,
// the operator's stop through its route, a relaunch, a process found gone and a charged death. Each
// is held against a held claim that is idle, working, suspended and ready under a project pause:
// its record goes and no notice is asked again, and only the idle claim sends its task. A launch
// that still counts, a record of the holder's earlier launch, a refused write and a write whose
// row the store did not settle clear nothing, and the task stays held.
func TestAHolderWhoseLaunchStopsCountingClearsTheHoldsItMade(t *testing.T) {
	t.Parallel()
	ends := []struct {
		name string
		end  func(r *backgroundRig)
	}{
		{"the outbox's suspend", func(r *backgroundRig) { r.suspend(r.implementer, r.writing, supervise.SuspendedByDaemon) }},
		{"the outbox's release", func(r *backgroundRig) { r.suspend(r.implementer, r.writing, supervise.SuspendedByReleased) }},
		{"the operator's stop", func(r *backgroundRig) { r.operatorStop(r.implementer) }},
		{"a relaunch", func(r *backgroundRig) { r.findGone(r.implementer, r.writing, false) }},
		{"a process found gone", func(r *backgroundRig) {
			r.claims.refuseRelaunches()
			r.findGone(r.implementer, r.writing, true)
		}},
		{"a charged death", func(r *backgroundRig) {
			r.claims.refuseRelaunches()
			r.findGone(r.implementer, r.writing, false)
		}},
	}
	helds := []struct {
		name  string
		sends bool
		hold  func(r *backgroundRig)
	}{
		{"idle", true, func(r *backgroundRig) {
			r.takeTurn(r.tester, r.waiting, time.Minute)
			// Past the grace a turn's end gets, so the tester's own end holds nothing.
			r.clock.advance(time.Minute)
			r.runs(r.implementer, r.writing)
			r.deliverTesterTask()
		}},
		{"working", false, func(r *backgroundRig) {
			r.runs(r.implementer, r.writing)
			r.deliverTesterTask()
			// A turn of the tester's own: its task was never sent, so the turn is not the task's.
			if err := r.waiting.Handle(r.ctx, supervise.StreamTurnStart{Claim: r.tester}); err != nil {
				r.t.Fatalf("the tester's turn: %v", err)
			}
		}},
		{"suspended", false, func(r *backgroundRig) {
			r.runs(r.implementer, r.writing)
			r.deliverTesterTask()
			r.suspend(r.tester, r.waiting, supervise.SuspendedByOperator)
		}},
		{"ready under a project pause", false, func(r *backgroundRig) {
			r.runs(r.implementer, r.writing)
			r.deliverTesterTask()
			r.pause.Store(1)
		}},
	}
	for _, held := range helds {
		for _, end := range ends {
			t.Run(held.name+", "+end.name, func(t *testing.T) {
				t.Parallel()
				r := newBackgroundRig(t)
				launch := r.writing.Claim().Generation
				held.hold(r)
				before := r.recorded(r.tester)
				if before == nil || before.Holder != r.implementer || before.HolderGeneration != launch || !before.NoticeQueued {
					t.Fatalf("the tester's task records %+v, want the implementer's launch %d, its notice queued", before, launch)
				}
				notices := len(r.noticesAsked())
				mark := r.fedCount()
				end.end(r)
				if r.pause.Load() > 0 {
					// A launch the pause's gate holds is stopped by the gate's own stop, the
					// timer the machine arms at once (supervise's pauseGate).
					r.clock.fire(0)
				}
				r.settle(r.implementer, r.tester)
				r.wantDecided(mark, r.implementer, launch, r.tester)
				r.wantLines(backgroundLaunchEndedLine, r.implementer, launch, r.tester)
				if hold := r.recorded(r.tester); hold != nil {
					t.Fatalf("the tester's task still records %+v", hold)
				}
				if asked := r.noticesAsked(); len(asked) != notices {
					t.Fatalf("notices asked again: %+v", asked[notices:])
				}
				if held.sends {
					r.requireTesterSent("once its holder's launch stopped counting")
				} else {
					r.requireHeld("the tester could not send when its holder's launch stopped counting")
				}
			})
		}
	}

	refused := []struct {
		name string
		end  func(r *backgroundRig)
	}{
		{"a launch that still counts", func(r *backgroundRig) { r.takeTurn(r.implementer, r.writing, time.Second) }},
		{"a refused suspend", func(r *backgroundRig) {
			r.claims.refuse(claimWriteRefusal())
			err := r.writing.Handle(r.ctx, supervise.RequestSuspend{Claim: r.implementer, Reason: "the outbox stops the claim", By: supervise.SuspendedByDaemon})
			var refusal *pgconn.PgError
			if !errors.As(err, &refusal) {
				r.t.Fatalf("the refused suspend answered %v, want the store's refusal", err)
			}
		}},
		{"a suspend whose row the store did not settle", func(r *backgroundRig) {
			r.claims.refuse(claimWriteRefusal())
			r.claims.failReads(errors.New("the store does not answer"))
			err := r.writing.Handle(r.ctx, supervise.RequestSuspend{Claim: r.implementer, Reason: "the outbox stops the claim", By: supervise.SuspendedByDaemon})
			var refusal *pgconn.PgError
			if !errors.As(err, &refusal) {
				r.t.Fatalf("the refused suspend answered %v, want the store's refusal", err)
			}
		}},
	}
	for _, row := range refused {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBackgroundRig(t)
			launch := r.runs(r.implementer, r.writing)
			r.deliverTesterTask()
			before := r.recorded(r.tester)
			mark := r.fedCount()
			row.end(r)
			r.writing.Wait()
			r.settle(r.tester)
			r.wantDecided(mark, r.implementer, launch)
			r.wantLines(backgroundLaunchEndedLine, r.implementer, launch)
			if hold := r.recorded(r.tester); hold == nil || hold.Episode != before.Episode {
				t.Fatalf("the tester's task records %+v, want the live hold %+v", hold, before)
			}
			r.requireHeld("the implementer's launch still counted")
		})
	}
	t.Run("a record of the holder's earlier launch", func(t *testing.T) {
		t.Parallel()
		r := newBackgroundRig(t)
		first := r.runs(r.implementer, r.writing)
		r.deliverTesterTask()
		// The tester's read of the hold the first relaunch ended fails, so its record keeps
		// naming that launch, for its retry timer.
		r.reports.failReads(errors.New("the activity store does not answer"))
		r.findGone(r.implementer, r.writing, false)
		r.settle(r.implementer, r.tester)
		r.reports.failReads(nil)
		second := r.writing.Claim().Generation
		before := r.recorded(r.tester)
		if second == first || before == nil || before.HolderGeneration != first {
			t.Fatalf("the implementer runs launch %d and the tester's task records %+v, want a relaunch past %d and the record of %d",
				second, before, first, first)
		}
		mark := r.fedCount()
		// Displaced, so it charges no second death against the launch budget, and the claim relaunches.
		r.findGone(r.implementer, r.writing, true)
		r.settle(r.implementer, r.tester)
		if third := r.writing.Claim().Generation; third == second {
			t.Fatalf("the implementer runs launch %d, want a relaunch past %d", third, second)
		}
		r.wantDecided(mark, r.implementer, second)
		r.wantLines(backgroundLaunchEndedLine, r.implementer, second)
		if hold := r.recorded(r.tester); hold == nil || hold.Episode != before.Episode {
			t.Fatalf("the tester's task records %+v, want the record of launch %d untouched (%+v)", hold, first, before)
		}
		r.requireHeld("the record names a launch the relaunch did not end")
	})
}

// The restore reads every recorded hold again once every claim has its machine, with no sweep
// after it: a holder that relaunched or left supervision while no daemon ran, and a clearing
// report a crash stored before its hook posted anything, each clear the record and send the held
// task; a hold that stands keeps its episode and asks no second notice.
func TestARestoreReadsEveryRecordedHoldAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		down   func(r *backgroundRig, launch uint64)
		gone   bool
		clears bool
	}{
		{name: "a holder that relaunched while no daemon ran", clears: true, down: func(r *backgroundRig, _ uint64) {
			r.claims.mu.Lock()
			defer r.claims.mu.Unlock()
			c := r.claims.claims[r.implementer]
			c.Generation++
			r.claims.claims[r.implementer] = c
		}},
		{name: "a holder no longer supervised", gone: true, clears: true},
		{name: "a clearing report a crash stored with no post", clears: true, down: func(r *backgroundRig, launch uint64) {
			r.clock.advance(time.Minute)
			r.reports.put(r.implementer, launch, supervise.ActivityReport{At: r.clock.Now()})
		}},
		{name: "a hold that stands"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBackgroundRig(t)
			launch := r.runs(r.implementer, r.writing)
			r.deliverTesterTask()
			before := r.recorded(r.tester)
			notices := len(r.noticesAsked())
			if row.down != nil {
				row.down(r, launch)
			}
			mark := r.fedCount()
			var gone []claim.Token
			if row.gone {
				gone = append(gone, r.implementer)
			}
			r.reboot(gone...)
			waiting, ok := r.sup.Machine(r.tester)
			if !ok {
				t.Fatal("the restart does not supervise the tester")
			}
			r.waiting = waiting
			r.settle(r.tester)
			r.wantDecided(mark, r.implementer, launch, r.tester)
			hold := r.recorded(r.tester)
			if row.clears {
				if hold != nil {
					t.Fatalf("the restored task still records %+v", hold)
				}
				r.requireTesterSent("once the restore read its hold again")
				return
			}
			if hold == nil || hold.Episode != before.Episode || !hold.NoticeQueued {
				t.Fatalf("the restored task records %+v, want the standing episode %+v", hold, before)
			}
			if asked := r.noticesAsked(); len(asked) != notices {
				t.Fatalf("the restore asked notices again: %+v", asked[notices:])
			}
			r.requireHeld("the implementer's job still ran across the restart")
		})
	}
}

// Two claims run background work and the recorded holder's ends while the held claim is
// suspended: the record names the other holder at once, in a new episode whose one notice goes to
// it, and the task is never left without the hold that holds it.
func TestAnotherHolderTakesTheRecordWhenTheFirstEnds(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		name string
		end  func(r *backgroundRig, launch uint64)
	}{
		{"a clearing report", func(r *backgroundRig, launch uint64) { r.clear(r.implementer, launch) }},
		{"a suspension", func(r *backgroundRig, _ uint64) {
			r.suspend(r.implementer, r.writing, supervise.SuspendedByDaemon)
		}},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			r := newBackgroundRig(t)
			reviewer, reviewing := r.ready(claim.RoleReviewer, fake.NewConn())
			launch := r.runs(r.implementer, r.writing)
			r.runs(reviewer, reviewing)
			r.deliverTesterTask()
			first := r.recorded(r.tester)
			if first == nil || first.Holder != r.implementer {
				t.Fatalf("the tester's task records %+v, want the implementer's hold, read first", first)
			}
			r.suspend(r.tester, r.waiting, supervise.SuspendedByOperator)
			notices := len(r.noticesAsked())
			mark := r.fedCount()
			end.end(r, launch)
			r.settle(r.implementer, r.tester, reviewer)
			r.wantDecided(mark, r.implementer, launch, r.tester)
			after := r.recorded(r.tester)
			if after == nil || after.Holder != reviewer || after.Episode == first.Episode || !after.NoticeQueued {
				t.Fatalf("the tester's task records %+v, want a new episode of the reviewer's hold, its notice queued", after)
			}
			asked := r.noticesAsked()[notices:]
			if len(asked) != 1 || asked[0].Holder != reviewer || asked[0].Episode != after.Episode {
				t.Fatalf("notices asked %+v, want the new episode's one notice to the reviewer", asked)
			}
			r.requireHeld("the tester is suspended")
		})
	}
}
