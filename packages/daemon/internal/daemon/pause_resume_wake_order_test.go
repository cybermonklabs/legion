package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
		checkPauseWakeRetry(t, false)
	})
	t.Run("a duplicate fulfills the wake before the retry", func(t *testing.T) {
		checkPauseWakeRetry(t, true)
	})
}

func checkPauseWakeRetry(t *testing.T, duplicate bool) {
	t.Helper()
	fault := &pauseWakeReadFailure{failed: make(chan claim.Token, 1)}
	w := newParkedPauseWakeWithStore(t, func(st supervise.Store) supervise.Store {
		fault.Store = st
		return fault
	})
	r := w.rig
	w.releaseStopWrite()
	if err := testwait.ReceiveWithin(t, pauseWakeWait, "the stop transaction result", pauseWakeWaitWhy, w.writeResult); err != nil {
		t.Fatalf("commit the pause's stop: %v", err)
	}
	testwait.ReceiveWithin(t, pauseWakeWait, "the pause timer to finish", pauseWakeWaitWhy, w.timerDone)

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
	if token := testwait.ReceiveWithin(t, pauseWakeWait, "the live wake's claim read to fail", pauseWakeWaitWhy, fault.failed); token != w.worker.Token {
		t.Fatalf("injected the read failure for %s, want %s", token, w.worker.Token)
	}
	drain := func(what string) {
		t.Helper()
		drained := make(chan struct{})
		w.sup.drained(w.worker.Token, drained)
		testwait.ReceiveWithin(t, pauseWakeWait, what, pauseWakeWaitWhy, drained)
	}
	drain("the supervisor to finish handling the failed wake")
	clock := w.sup.deps.Clock.(*waveClock)
	probe := w.sup.deps.Timeouts.Probe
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
		t.Fatalf("after the claim read failed, the live supervisor made %d replacement launches (%d resume, %d spawn), want 1", got, len(resumes), len(spawns))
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

type pauseWakeReadFailure struct {
	supervise.Store
	armed  atomic.Bool
	failed chan claim.Token
}

func (s *pauseWakeReadFailure) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.failed <- token
		return supervise.Claim{}, false, errors.New("the live pause wake's claim read failed once")
	}
	return s.Store.ReadClaim(ctx, token)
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

func newParkedPauseWakeWithStore(t *testing.T, wrap func(supervise.Store) supervise.Store) parkedPauseWake {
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
	if wrap != nil {
		sup.deps.Store = wrap(sup.deps.Store)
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
		clock.advance(0)
	}()
	testwait.ReceiveWithin(t, pauseWakeWait, "the stop write after the pause timer read that the pause still held", pauseWakeWaitWhy, atStopWrite)
	if ev, ok := machine.Deciding().(supervise.Timer); !ok || ev.Kind != supervise.TimerPause {
		t.Fatalf("the held stop write came from %T (%v), want the pause timer", machine.Deciding(), machine.Deciding())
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
