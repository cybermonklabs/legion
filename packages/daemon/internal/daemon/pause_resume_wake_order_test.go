package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

var pauseWakeCommitOrders = [...]struct {
	name        string
	resumeFirst bool
}{
	{name: "resume commits before the stop write", resumeFirst: true},
	{name: "stop commits before resume"},
}

const (
	pauseWakeWait    = 20 * time.Second
	pauseWakeWaitWhy = "the controlled transaction and supervisor decisions run on the local fixture"
)

func TestPauseResumeDeliversParkedWakeInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range pauseWakeCommitOrders {
		t.Run(tc.name, func(t *testing.T) {
			w := newParkedPauseWake(t)
			r, sup, rt := w.rig, w.sup, w.rt
			held, worker, machine := w.held, w.worker, w.machine
			readClaim := func() supervise.Claim { return w.claimIn(r.st) }
			if tc.resumeFirst {
				r.resume()
			}
			if p, err := r.st.PauseByID(r.ctx, held.ID); err != nil || p.Ended() != tc.resumeFirst {
				t.Fatalf("at the stop write barrier, stored pause ended = %t (error %v), want %t", p.Ended(), err, tc.resumeFirst)
			}
			if c := readClaim(); c.State != supervise.StateLaunching || c.Locator != nil {
				t.Fatalf("at the stop write barrier, stored claim is %s with process %v, want a parked launch", c.State, c.Locator)
			}
			if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != 0 {
				t.Fatalf("the parked wake started %d processes before the stop write, want 0", got)
			}

			w.releaseStopWrite()
			t.Logf("the pause's stop transaction answered %v", testwait.ReceiveWithin(t, pauseWakeWait, "the stop transaction result", pauseWakeWaitWhy, w.writeResult))
			testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, w.timerDone)
			if !tc.resumeFirst {
				if c := readClaim(); c.State != supervise.StateQueued || c.Locator != nil {
					t.Fatalf("before resume, stored claim is %s with process %v, want queued with no process", c.State, c.Locator)
				}
				if stops := r.stopsOf(held.ID, worker.Token); len(stops) != 1 || stops[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
					t.Fatalf("before resume, stored stops = %+v, want one stopped with a launch owed", stops)
				}
				r.resume()
			}
			drained := make(chan struct{})
			sup.drained(worker.Token, drained)
			testwait.ReceiveWithin(t, pauseWakeWait, "the supervisor to handle the resume's events", pauseWakeWaitWhy, drained)
			testwait.Returns(t, "the worker's launch decisions to finish", machine.Wait)

			spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume")
			if got := len(spawns) + len(resumes); got != 1 {
				t.Fatalf("replacement runtime launches = %d (%d resume, %d spawn), want 1", got, len(resumes), len(spawns))
			}
			if len(resumes) != 1 || resumes[0].Spec.Claim != worker.Token || resumes[0].Spec.ResumeSession != worker.Session {
				t.Fatalf("replacement did not resume the kept session %q of %s", worker.Session, worker.Token)
			}
			if c := readClaim(); c.Locator == nil || c.Generation <= worker.Generation {
				t.Fatalf("the replacement left generation %d with process %v, want a recorded process after generation %d", c.Generation, c.Locator, worker.Generation)
			}
		})
	}
}

func TestPauseResumeKeepsTheLateStopWakeWhenItsCommitReplyIsLost(t *testing.T) {
	t.Parallel()
	t.Run("the committed wake is delivered", func(t *testing.T) {
		checkLatePauseStopReplay(t, nil)
	})
	t.Run("a later cancellation stands", func(t *testing.T) {
		checkLatePauseStopReplay(t, func(c *supervise.Claim) { c.BootRelaunchCancelled = true })
	})
	t.Run("a newer generation stands", func(t *testing.T) {
		checkLatePauseStopReplay(t, func(c *supervise.Claim) { c.Generation++ })
	})
}

func checkLatePauseStopReplay(t *testing.T, changeClaim func(*supervise.Claim)) {
	t.Helper()
	var fault *testdb.CommitFault
	w := newParkedPauseWakeWithStore(t, func(r *pauseRig, sup *supervisor) {
		var proxied *store.Store
		proxied, fault = faultedStoreOf(t, r.st)
		r.pauses.store = proxied
		onTheClaimsStore(sup, proxied, false)
	})
	r := w.rig
	waking := make(chan struct{}, 1)
	w.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if spawn, ok := ev.(supervise.RequestSpawn); ok && token == w.worker.Token && spawn.Unfinished &&
			spawn.UnfinishedGeneration != nil && *spawn.UnfinishedGeneration == w.worker.Generation {
			select {
			case waking <- struct{}{}:
			default:
			}
		}
	}
	r.resume()
	fired := fault.Cut("insert into project_pause_stops", testdb.CutAfterCommitRefusing)
	w.releaseStopWrite()
	testdb.Met(t, fired)
	err := testwait.ReceiveWithin(t, pauseWakeWait, "the late stop's lost commit reply", pauseWakeWaitWhy, w.writeResult)
	if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the late stop returned %v, want ErrCommitOutcomeUnknown", err)
	}
	testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, w.timerDone)
	parked := w.claimIn(r.st)
	if parked.State != supervise.StateQueued || parked.Generation != w.worker.Generation ||
		parked.Locator != nil || !parked.BootRelaunchOwed {
		t.Fatalf("the late stop committed state %s at generation %d with process %+v and wake owed %t, want its queued wake",
			parked.State, parked.Generation, parked.Locator, parked.BootRelaunchOwed)
	}
	wantResumes, wantGeneration := 1, parked.Generation+1
	if changeClaim != nil {
		changeClaim(&parked)
		if _, err := r.st.PutClaim(r.ctx, parked); err != nil {
			t.Fatalf("write the claim change after the late stop committed: %v", err)
		}
		if current := w.claimIn(r.st); current.Generation != parked.Generation || current.BootRelaunchOwed {
			t.Fatalf("after the later write, stored generation is %d with wake owed %t, want generation %d without a wake",
				current.Generation, current.BootRelaunchOwed, parked.Generation)
		}
		wantResumes, wantGeneration = 0, parked.Generation
	}

	fault.Refuse(false)
	testwait.ReceiveWithin(t, pauseWakeWait, "the commit hook's generation-bound wake", pauseWakeWaitWhy, waking)
	drained := make(chan struct{})
	w.sup.drained(w.worker.Token, drained)
	testwait.ReceiveWithin(t, pauseWakeWait, "the supervisor to handle the reconciled wake", pauseWakeWaitWhy, drained)
	spawns, resumes := w.rt.CallsOf("Spawn"), w.rt.CallsOf("Resume")
	if len(resumes) != wantResumes || len(spawns) != 0 {
		t.Fatalf("after reconciling the late stop, got %d spawns and %d resumes, want zero spawns and %d resumes",
			len(spawns), len(resumes), wantResumes)
	}
	if wantResumes != 0 && (resumes[0].Spec.ResumeSession != w.worker.Session || resumes[0].Spec.Generation != wantGeneration) {
		t.Fatalf("the wake resumed %q at generation %d, want %q at generation %d",
			resumes[0].Spec.ResumeSession, resumes[0].Spec.Generation, w.worker.Session, wantGeneration)
	}
	if c := w.claimIn(r.st); c.Generation != wantGeneration || (c.Locator != nil) != (wantResumes != 0) || c.BootRelaunchOwed {
		t.Fatalf("after repair, stored generation is %d with process %+v and wake owed %t, want generation %d with process present %t",
			c.Generation, c.Locator, c.BootRelaunchOwed, wantGeneration, wantResumes != 0)
	}
	if stops := r.stopsOf(w.held.ID, w.worker.Token); len(stops) != 1 || stops[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("after repair, stored stops = %+v, want one stopped with a launch owed", stops)
	}
}

func TestALatePauseStopReplayKeepsTheNewerClaimDelivery(t *testing.T) {
	t.Parallel()
	w := newParkedPauseWake(t)
	r := w.rig
	w.sup.halt()
	r.resume()
	w.releaseStopWrite()
	if err := testwait.ReceiveWithin(t, pauseWakeWait, "the late pause stop to commit", pauseWakeWaitWhy, w.writeResult); err != nil {
		t.Fatalf("commit the late stop: %v", err)
	}
	testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, w.timerDone)

	stopped := w.claimIn(r.st)
	if !stopped.BootRelaunchOwed {
		t.Fatal("the committed late stop left no wake to replay")
	}
	newer := stopped
	newer.Generation++
	newWork := supervise.Delivery{ID: "new-delivery", Task: "finish the new work", QueuedAt: w.sup.deps.Clock.Now()}
	if _, err := r.st.PutClaimAndDelivery(r.ctx, newer, newWork); err != nil {
		t.Fatalf("write the newer generation's delivery: %v", err)
	}
	if current := w.claimIn(r.st); current.Generation != newer.Generation || current.Pending == nil || current.Pending.ID != newWork.ID {
		t.Fatalf("before replay, stored generation is %d with delivery %+v, want generation %d with delivery %s",
			current.Generation, current.Pending, newer.Generation, newWork.ID)
	}
	stopped.BootRelaunchOwed, stopped.BootRelaunchCancelled = false, true
	oldWork := supervise.Delivery{ID: "old-delivery", Task: "finish the old work", QueuedAt: newWork.QueuedAt}
	if err := r.pauses.launchOwed(r.ctx, stopped, w.held.ID, func(ctx context.Context) error {
		_, err := r.st.PutClaimAndDelivery(ctx, stopped, oldWork)
		return err
	}); err != nil {
		t.Fatalf("replay the committed late stop with its older delivery: %v", err)
	}
	got := w.claimIn(r.st)
	if got.Generation != newer.Generation || got.BootRelaunchOwed || got.Pending == nil || got.Pending.ID != newWork.ID {
		t.Fatalf("after replay, generation %d owes a wake %t and holds delivery %+v, want generation %d with no wake and delivery %s",
			got.Generation, got.BootRelaunchOwed, got.Pending, newer.Generation, newWork.ID)
	}
}

func TestPauseResumeRecoversParkedWakeAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range pauseWakeCommitOrders {
		t.Run(tc.name, func(t *testing.T) {
			w := newParkedPauseWake(t)
			r, worker, held := w.rig, w.worker, w.held
			parkedGeneration := worker.Generation
			assertPauseEnded := func(want bool) {
				t.Helper()
				p, err := r.st.PauseByID(r.ctx, held.ID)
				if err != nil || p.Ended() != want {
					t.Fatalf("stored pause %d ended = %t (error %v), want %t", held.ID, p.Ended(), err, want)
				}
			}
			assertQueued := func(st *store.Store, when string) {
				t.Helper()
				c := w.claimIn(st)
				if c.State != supervise.StateQueued || c.Generation != parkedGeneration || c.Locator != nil || c.Session != worker.Session {
					t.Fatalf("%s: stored claim is %s at generation %d with process %+v and session %q, want queued at generation %d with no process and session %q",
						when, c.State, c.Generation, c.Locator, c.Session, parkedGeneration, worker.Session)
				}
			}
			if tc.resumeFirst {
				w.sup.halt()
				r.resume()
			}
			assertPauseEnded(tc.resumeFirst)
			if c := w.claimIn(r.st); c.State != supervise.StateLaunching || c.Generation != parkedGeneration || c.Locator != nil {
				t.Fatalf("at the stop write barrier, stored claim is %s at generation %d with process %+v, want a parked launch at generation %d",
					c.State, c.Generation, c.Locator, parkedGeneration)
			}
			w.releaseStopWrite()
			if err := testwait.ReceiveWithin(t, pauseWakeWait, "the stop transaction result", pauseWakeWaitWhy, w.writeResult); err != nil {
				t.Fatalf("commit the pause's stop: %v", err)
			}
			testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, w.timerDone)
			if !tc.resumeFirst {
				assertQueued(r.st, "before resume")
				w.sup.halt()
				r.resume()
			}

			assertPauseEnded(true)
			if stops := r.stopsOf(held.ID, worker.Token); len(stops) != 1 || stops[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
				t.Fatalf("before restart, stored stops = %+v, want one stopped with a launch owed", stops)
			}
			if got := r.count(`select count(*) from issues where key = $1`, worker.Issue); got != 0 {
				t.Fatalf("before restart, %s has %d local issue records, want 0", worker.Issue, got)
			}
			assertQueued(r.st, "before restart")
			if got := len(w.rt.CallsOf("Spawn")) + len(w.rt.CallsOf("Resume")); got != 0 {
				t.Fatalf("first daemon made %d process requests, want 0", got)
			}
			w.sup.stop()
			r.st.Close()

			ctx := pg.Worker(r.ctx, pg.ClassSupervise)
			openStore := func() *store.Store {
				t.Helper()
				st, err := testpg.OpenStore(ctx, r.pool.Config().ConnString())
				if err != nil {
					t.Fatalf("reopen the store: %v", err)
				}
				t.Cleanup(st.Close)
				return st
			}
			restore := func(st *store.Store) *fake.Runtime {
				t.Helper()
				sup, rt := newOutboxSupervisor(t, worker.Project, t.TempDir())
				onTheClaimsStore(sup, st, false)
				sup.deps.PluginContract = api.DaemonAPIVersion()
				claims, err := sup.LiveClaims(ctx)
				if err != nil {
					t.Fatalf("read the boot's live claims: %v", err)
				}
				if len(claims) != 1 || claims[0].Token != worker.Token {
					t.Fatalf("the boot read %v, want claim %s alone", claims, worker.Token)
				}
				unfinished, err := sup.restore(ctx, claims)
				if err != nil {
					t.Fatalf("restore the boot's live claims: %v", err)
				}
				boot := &supervision{log: sup.log, supervisor: sup, runtime: rt, refreshGate: sup.deps.RefreshGate}
				if refused := boot.launchUnfinished(ctx, waitingLaunches(unfinished)); len(refused) != 0 {
					t.Errorf("the boot refused unfinished launches %v", refused)
				}
				sup.stop()
				return rt
			}

			secondStore := openStore()
			assertQueued(secondStore, "after reopening the store")
			secondRuntime := restore(secondStore)
			spawns, resumes := secondRuntime.CallsOf("Spawn"), secondRuntime.CallsOf("Resume")
			if got := len(spawns) + len(resumes); got != 1 {
				t.Fatalf("second boot made %d replacement launches (%d resume, %d spawn), want 1", got, len(resumes), len(spawns))
			}
			wantGeneration := parkedGeneration + 1
			if len(resumes) != 1 || resumes[0].Spec.Claim != worker.Token || resumes[0].Spec.ResumeSession != worker.Session ||
				resumes[0].Spec.Generation != wantGeneration {
				t.Fatalf("second boot made resume requests %+v, want one for claim %s, session %q, generation %d",
					resumes, worker.Token, worker.Session, wantGeneration)
			}
			replacement := w.claimIn(secondStore)
			if replacement.Generation != wantGeneration || replacement.Locator == nil || replacement.Locator.Claim != worker.Token ||
				replacement.Session != worker.Session {
				t.Fatalf("second boot recorded generation %d with process %+v and session %q, want generation %d with a process for %s and session %q",
					replacement.Generation, replacement.Locator, replacement.Session, wantGeneration, worker.Token, worker.Session)
			}
			secondStore.Close()

			thirdStore := openStore()
			thirdRuntime := restore(thirdStore)
			if got := len(thirdRuntime.CallsOf("Spawn")) + len(thirdRuntime.CallsOf("Resume")); got != 0 {
				t.Fatalf("third boot made %d duplicate launches, want 0", got)
			}
			if c := w.claimIn(thirdStore); c.Generation != wantGeneration || c.Locator == nil ||
				c.Locator.Incarnation != replacement.Locator.Incarnation {
				t.Fatalf("third boot recorded generation %d with process %+v, want generation %d with process %+v",
					c.Generation, c.Locator, wantGeneration, replacement.Locator)
			}
		})
	}
}

func TestParkedPauseWakeSurvivesAdmissionAndHonorsAnEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		end        bool
		wantStarts int
	}{
		{name: "an older admission preserves the wake", wantStarts: 1},
		{name: "an older admission cannot revive an ended wake", end: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newParkedPauseWake(t)
			r := w.rig
			w.releaseStopWrite()
			if err := testwait.ReceiveWithin(t, pauseWakeWait, "the stop transaction result", pauseWakeWaitWhy, w.writeResult); err != nil {
				t.Fatalf("commit the pause's stop: %v", err)
			}
			testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, w.timerDone)
			snapshot := w.claimIn(r.st)

			atResume := make(chan struct{})
			allowResume := make(chan struct{})
			release := sync.OnceFunc(func() { close(allowResume) })
			t.Cleanup(release)
			w.sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
				if _, ok := ev.(supervise.ResumePause); ok {
					close(atResume)
					<-allowResume
				}
			}
			r.resume()
			testwait.ReceiveWithin(t, pauseWakeWait, "the supervisor to take the resume event", pauseWakeWaitWhy, atResume)
			if tc.end {
				snapshot = w.claimIn(r.st)
				if err := w.machine.Handle(r.ctx, supervise.RequestEnd{Claim: w.worker.Token, Reason: "end the worker before its pause wake"}); err != nil {
					t.Fatalf("end the queued worker: %v", err)
				}
			}
			if _, err := r.st.AdmitClaim(r.ctx, snapshot); err != nil {
				t.Fatalf("write the older queued claim: %v", err)
			}
			release()
			drained := make(chan struct{})
			w.sup.drained(w.worker.Token, drained)
			testwait.ReceiveWithin(t, pauseWakeWait, "the supervisor to handle the resume's events", pauseWakeWaitWhy, drained)
			if got := len(w.rt.CallsOf("Spawn")) + len(w.rt.CallsOf("Resume")); got != tc.wantStarts {
				t.Fatalf("the wake made %d process requests, want %d", got, tc.wantStarts)
			}
			if tc.end {
				if c := w.claimIn(r.st); c.State != supervise.StateQueued || c.Generation != w.worker.Generation || c.Locator != nil {
					t.Fatalf("after cancellation, stored claim is %s at generation %d with process %+v, want queued at generation %d with no process",
						c.State, c.Generation, c.Locator, w.worker.Generation)
				}
			}
		})
	}
}

func TestPauseResumeRetriesLiveWakeAfterClaimReadFailure(t *testing.T) {
	t.Parallel()
	t.Run("one failed read is retried", func(t *testing.T) {
		checkPauseWakeRetry(t, &pauseWakeFailure{}, false)
	})
	t.Run("a duplicate fulfills the wake before the retry", func(t *testing.T) {
		checkPauseWakeRetry(t, &pauseWakeFailure{}, true)
	})
}

func TestPauseResumeRetriesLiveWakeAfterClaimAdmissionFailure(t *testing.T) {
	t.Parallel()
	t.Run("one failed admission is retried", func(t *testing.T) {
		checkPauseWakeRetry(t, &pauseWakeFailure{admit: true}, false)
	})
	t.Run("a duplicate fulfills the wake before the retry", func(t *testing.T) {
		checkPauseWakeRetry(t, &pauseWakeFailure{admit: true}, true)
	})
	t.Run("failed admission after a write refusal is retried", func(t *testing.T) {
		refusal := &pgconn.PgError{Code: "23514", Message: "the preceding claim write was refused"}
		checkPauseWakeRetry(t, &pauseWakeFailure{admit: true, refusal: refusal}, false)
	})
}

func checkPauseWakeRetry(t *testing.T, fault *pauseWakeFailure, duplicate bool) {
	t.Helper()
	fault.failed = make(chan claim.Token, 1)
	w := newParkedPauseWakeWithStore(t, func(_ *pauseRig, sup *supervisor) {
		fault.Store, sup.deps.Store = sup.deps.Store, fault
	})
	r := w.rig
	w.releaseStopWrite()
	if err := testwait.ReceiveWithin(t, pauseWakeWait, "the stop transaction result", pauseWakeWaitWhy, w.writeResult); err != nil {
		t.Fatalf("commit the pause's stop: %v", err)
	}
	testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, w.timerDone)
	if fault.refusal != nil {
		fault.refuse.Store(true)
		err := w.machine.Handle(r.ctx, supervise.RequestSpawn{Claim: w.worker.Token})
		if !errors.Is(err, fault.refusal) || w.machine.Published().State != supervise.StateQueued {
			t.Fatalf("the preceding spawn answered %v and left state %s, want the write refusal and the queued claim",
				err, w.machine.Published().State)
		}
	}

	first := make(chan supervise.RequestSpawn, 1)
	var attempts atomic.Int32
	w.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		spawn, ok := ev.(supervise.RequestSpawn)
		if token == w.worker.Token && ok && spawn.Unfinished && spawn.UnfinishedGeneration != nil &&
			*spawn.UnfinishedGeneration == w.worker.Generation && attempts.Add(1) == 1 {
			fault.armed.Store(true)
			first <- spawn
		}
	}
	r.resume()
	if held, err := r.st.PauseByID(r.ctx, w.held.ID); err != nil || !held.Ended() {
		t.Fatalf("stored pause %d ended = %t (error %v), want a committed resume", w.held.ID, held.Ended(), err)
	}
	clock := w.sup.deps.Clock.(*waveClock)
	probe := w.sup.deps.Timeouts.Probe
	drain := func(what string) {
		t.Helper()
		drained := make(chan struct{})
		w.sup.drained(w.worker.Token, drained)
		testwait.ReceiveWithin(t, pauseWakeWait, what, pauseWakeWaitWhy, drained)
	}
	if fault.refusal != nil {
		drain("the live wake to wait out the write refusal")
		if !fault.armed.Load() {
			t.Fatal("the live wake attempted admission before the write refusal window ended")
		}
		clock.advance(probe)
	}
	if token := testwait.ReceiveWithin(t, pauseWakeWait, "the live wake's first attempt to fail", pauseWakeWaitWhy, fault.failed); token != w.worker.Token {
		t.Fatalf("injected the wake failure for %s, want %s", token, w.worker.Token)
	}
	drain("the supervisor to finish handling the failed wake")
	if parked := w.claimIn(r.st); parked.State != supervise.StateQueued || parked.Generation != w.worker.Generation ||
		parked.Locator != nil || !parked.BootRelaunchOwed {
		t.Fatalf("after the failed wake, stored claim is %s at generation %d with process %+v and wake owed %t, want its queued wake",
			parked.State, parked.Generation, parked.Locator, parked.BootRelaunchOwed)
	}
	if duplicate {
		spawn := testwait.ReceiveWithin(t, pauseWakeWait, "the first generation-bound spawn", pauseWakeWaitWhy, first)
		if !w.sup.post(w.worker.Token, spawn) {
			t.Fatal("the supervisor did not accept the duplicate wake")
		}
		drain("the duplicate wake to launch before the retry time")
	} else {
		clock.advance(probe)
		drain("the supervisor to handle events due at the retry time")
	}

	spawns, resumes := w.rt.CallsOf("Spawn"), w.rt.CallsOf("Resume")
	if got := len(spawns) + len(resumes); got != 1 {
		t.Fatalf("after the first wake failed, the live supervisor made %d replacement launches (%d resume, %d spawn), want 1", got, len(resumes), len(spawns))
	}
	wantGeneration := w.worker.Generation + 1
	if len(resumes) != 1 || resumes[0].Spec.Claim != w.worker.Token || resumes[0].Spec.ResumeSession != w.worker.Session ||
		resumes[0].Spec.Generation != wantGeneration {
		t.Fatalf("the live supervisor made resume requests %+v, want one for claim %s, session %q, generation %d",
			resumes, w.worker.Token, w.worker.Session, wantGeneration)
	}
	replacement := w.claimIn(r.st)
	if replacement.Generation != wantGeneration || replacement.Locator == nil || replacement.Locator.Claim != w.worker.Token {
		t.Fatalf("the live supervisor recorded generation %d with process %+v, want generation %d with a process for %s",
			replacement.Generation, replacement.Locator, wantGeneration, w.worker.Token)
	}
	if !duplicate {
		return
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("before the retry time, the inbox handled %d wakes, want the failed wake and its duplicate", got)
	}
	clock.advance(probe)
	drain("the supervisor to handle the first retry interval")
	clock.advance(probe)
	drain("the supervisor to handle the second retry interval")
	if got := attempts.Load() - 2; got > 1 {
		t.Errorf("after the replacement was recorded, the inbox handled %d stale wake attempts, want at most 1", got)
	}
	if got := len(w.rt.CallsOf("Spawn")) + len(w.rt.CallsOf("Resume")); got != 1 {
		t.Errorf("after two retry intervals, the live supervisor made %d replacement launches, want 1", got)
	}
	if c := w.claimIn(r.st); c.Generation != wantGeneration || c.Locator == nil || c.Locator.Incarnation != replacement.Locator.Incarnation {
		t.Errorf("after two retry intervals, stored generation is %d with process %+v, want generation %d with process %+v",
			c.Generation, c.Locator, wantGeneration, replacement.Locator)
	}
}

func TestAPauseWakeSurvivesAnOrdinarySpawnWhoseDeferredAdmissionFails(t *testing.T) {
	t.Parallel()
	checkPauseWakeAfterOrdinaryAdmissionFailure(t, false)
}

func TestAPauseWakeSurvivesAnOrdinarySpawnWhoseStepLeaves(t *testing.T) {
	t.Parallel()
	checkPauseWakeAfterOrdinaryAdmissionFailure(t, true)
}

func checkPauseWakeAfterOrdinaryAdmissionFailure(t *testing.T, stepLeaves bool) {
	t.Helper()
	var stepStands atomic.Bool
	stepStands.Store(true)
	fault := &pauseWakeFailure{
		admit: true, failed: make(chan claim.Token, 1),
		refusal: &pgconn.PgError{Code: "23514", Message: "the preceding claim write was refused"},
	}
	w := newParkedPauseWakeWithStore(t, func(r *pauseRig, sup *supervisor) {
		fault.Store, sup.deps.Store = sup.deps.Store, fault
		if stepLeaves {
			sup.deps.Log = r.pauses.log
			sup.deps.StepStands = func(_ context.Context, _ supervise.Claim, step supervise.Delivery) (bool, error) {
				return step.Phase != phase.Implementing || stepStands.Load(), nil
			}
		}
	})
	r := w.rig
	w.releaseStopWrite()
	if err := testwait.ReceiveWithin(t, pauseWakeWait, "the stop transaction result", pauseWakeWaitWhy, w.writeResult); err != nil {
		t.Fatalf("commit the pause's stop: %v", err)
	}
	testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, w.timerDone)
	fault.refuse.Store(true)
	if err := w.machine.Handle(r.ctx, supervise.RequestSpawn{Claim: w.worker.Token}); !errors.Is(err, fault.refusal) {
		t.Fatalf("the launch preceding the pause wake returned %v, want the write refusal", err)
	}

	ordinary := make(chan error, 1)
	var competing atomic.Bool
	w.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		spawn, ok := ev.(supervise.RequestSpawn)
		if token != w.worker.Token || !ok || !spawn.Unfinished || spawn.UnfinishedGeneration == nil ||
			*spawn.UnfinishedGeneration != w.worker.Generation || !competing.CompareAndSwap(false, true) {
			return
		}
		fault.armed.Store(true)
		request := supervise.RequestSpawn{Claim: token}
		if stepLeaves {
			request.Start = supervise.StartWork{Phase: phase.Implementing, Generation: 1}
		}
		ordinary <- w.machine.Handle(r.ctx, request)
	}
	r.resume()
	if err := testwait.ReceiveWithin(t, pauseWakeWait, "the competing ordinary spawn to enter the write hold", pauseWakeWaitWhy, ordinary); err != nil {
		t.Fatalf("the competing spawn answered %v, want it to wait out the hold", err)
	}
	drain := func() {
		drained := make(chan struct{})
		w.sup.drained(w.worker.Token, drained)
		testwait.ReceiveWithin(t, pauseWakeWait, "the supervisor to drain the pause wake", pauseWakeWaitWhy, drained)
	}
	drain()
	if !fault.armed.Load() {
		t.Fatal("the competing ordinary spawn attempted admission before the write hold ended")
	}
	if claim := w.claimIn(r.st); !claim.BootRelaunchOwed || claim.Locator != nil {
		t.Fatalf("the stored pause wake = %t and process %+v, want the wake still owed without a process", claim.BootRelaunchOwed, claim.Locator)
	}
	clock := w.sup.deps.Clock.(*waveClock)
	clock.advance(w.sup.deps.Timeouts.Probe)
	drain()
	if token := testwait.ReceiveWithin(t, pauseWakeWait, "the ordinary spawn's deferred admission to fail", pauseWakeWaitWhy, fault.failed); token != w.worker.Token {
		t.Fatalf("failed admission for %s, want %s", token, w.worker.Token)
	}
	if stepLeaves {
		const row = 19
		if err := w.machine.StartedBy(r.ctx, row, nil); err != nil {
			t.Fatalf("write a start row while the ordinary admission retries: %v", err)
		}
		if c := w.claimIn(r.st); c.LastStartRow != row || !c.BootRelaunchOwed || c.Locator != nil {
			t.Fatalf("the claim kept start row %d, wake owed %t and process %+v, want row %d with only its wake owed",
				c.LastStartRow, c.BootRelaunchOwed, c.Locator, row)
		}
		stepStands.Store(false)
	}
	for range 3 {
		clock.advance(w.sup.deps.Timeouts.Probe)
		drain()
	}
	testwait.Returns(t, "the worker to finish handling its retried start", w.machine.Wait)
	assertPauseWakeStartsOnceThroughRestart(t, r, w.worker, w.sup, w.rt)
}

type pauseWakeFailure struct {
	supervise.Store
	admit   bool
	refusal *pgconn.PgError
	refuse  atomic.Bool
	armed   atomic.Bool
	failed  chan claim.Token
}

func (s *pauseWakeFailure) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if !s.admit && s.armed.CompareAndSwap(true, false) {
		s.failed <- token
		return supervise.Claim{}, false, errors.New("the live pause wake's claim read failed once")
	}
	return s.Store.ReadClaim(ctx, token)
}

func (s *pauseWakeFailure) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if s.refuse.CompareAndSwap(true, false) {
		return supervise.Claim{}, s.refusal
	}
	if s.admit && s.armed.CompareAndSwap(true, false) {
		s.failed <- c.Token
		return supervise.Claim{}, &pgconn.PgError{Code: "40001", Message: "the live pause wake's admission could not serialize"}
	}
	return s.Store.AdmitClaim(ctx, c)
}

type parkedPauseWake struct {
	rig              *pauseRig
	sup              *supervisor
	rt               *fake.Runtime
	held             store.Pause
	worker           supervise.Claim
	machine          *supervise.Machine
	releaseStopWrite func()
	writeResult      <-chan error
	timerDone        <-chan struct{}
}

func newParkedPauseWake(t *testing.T) parkedPauseWake {
	t.Helper()
	return newParkedPauseWakeWithStore(t, nil)
}

func newParkedPauseWakeWithStore(t *testing.T, configure func(*pauseRig, *supervisor)) parkedPauseWake {
	t.Helper()
	r := newPauseRig(t)
	var err error
	r.pauses.service, err = pause.New(pause.Options{Store: r.st, Records: record.NewStore(),
		Project: r.pauses.project, Effects: r.pauses, Log: r.pauses.log})
	if err != nil {
		t.Fatal(err)
	}
	sup, rt := r.supervisor()
	onTheClaimsStore(sup, r.st, false)
	if configure != nil {
		configure(r, sup)
	}
	r.pauses.supervisor = sup
	clock := newWaveClock()
	sup.deps.Clock, rt.Now = clock, clock.Now
	sup.deps.Timeouts.ClaimWrite = time.Minute
	sup.deps.Timeouts.Boot = time.Minute

	atStopWrite := make(chan struct{}, 1)
	allowStopWrite := make(chan struct{})
	release := sync.OnceFunc(func() { close(allowStopWrite) })
	writeResult := make(chan error, 1)
	sup.deps.PauseStands = r.pauses.pauseStands
	sup.deps.PauseLaunchOwed = func(ctx context.Context, c supervise.Claim, id int64, write func(context.Context) error) error {
		select {
		case atStopWrite <- struct{}{}:
		default:
		}
		select {
		case <-allowStopWrite:
		case <-ctx.Done():
			return ctx.Err()
		}
		err := r.pauses.launchOwed(ctx, c, id, write)
		select {
		case writeResult <- err:
		default:
		}
		return err
	}

	held := r.pauseLegion()
	const unrecordedIssue = "LEGION-301"
	if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", unrecordedIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the unrecorded issue's tree: %v", err)
	}
	worker, err := r.st.AdmitClaim(r.ctx, supervise.Claim{Token: mustClaimToken(t, unrecordedIssue, claim.RoleImplementer),
		Project: "legion", Tree: unrecordedIssue, Issue: unrecordedIssue, Role: claim.RoleImplementer,
		Generation: 1, ServingGeneration: 1, State: supervise.StateQueued, Session: "ses-implementer"})
	if err != nil {
		t.Fatalf("admit the worker with a kept session: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, r.ctx, worker)
	if err != nil {
		t.Fatalf("load the worker's machine: %v", err)
	}
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: worker.Token}); err != nil {
		t.Fatalf("request a launch under the pause: %v", err)
	}
	timerDone := make(chan struct{})
	t.Cleanup(func() {
		release()
		testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, timerDone)
	})
	go func() {
		defer close(timerDone)
		_ = machine.Handle(r.ctx, supervise.RequestEnd{Claim: worker.Token, Pause: held.ID, Reason: "legacy Pause already asked for the stop"})
	}()
	testwait.ReceiveWithin(t, pauseWakeWait, "the historical stop to reach its durable write", pauseWakeWaitWhy, atStopWrite)
	if ev, ok := machine.Deciding().(supervise.RequestEnd); !ok || ev.Pause != held.ID {
		t.Fatalf("the held stop write came from %T (%v), want the historical stop for pause %d", machine.Deciding(), machine.Deciding(), held.ID)
	}
	return parkedPauseWake{
		rig: r, sup: sup, rt: rt, held: held, worker: worker, machine: machine,
		releaseStopWrite: release, writeResult: writeResult, timerDone: timerDone,
	}
}

func (w parkedPauseWake) claimIn(st *store.Store) supervise.Claim {
	w.rig.t.Helper()
	c, found, err := st.ReadClaim(w.rig.ctx, w.worker.Token)
	if err != nil || !found {
		w.rig.t.Fatalf("read the worker's claim: found %t, error %v", found, err)
	}
	return c
}
