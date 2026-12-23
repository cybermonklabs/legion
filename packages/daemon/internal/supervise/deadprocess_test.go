package supervise

import (
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestReadProcessAnswersEachVerdictAndRecordsProcessGone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		probe   fake.ProbeResult
		want    ProcessRead
		gone    bool
		charged bool
	}{
		{"nothing is there", fake.ProbeResult{Kind: runtime.Gone}, ProcessGone, true, true},
		{"what is there is not the process the claim records", fake.ProbeResult{Kind: runtime.NotRecordedProcess}, ProcessGone, true, true},
		{"the process is running", fake.ProbeResult{Kind: runtime.Alive}, ProcessRuns, false, false},
		{"the process is running at a stale address", fake.ProbeResult{Kind: runtime.StaleAddress}, ProcessRuns, false, false},
		{"the runtime cannot say what became of it", fake.ProbeResult{Kind: runtime.Uncertain}, ProcessUnanswered, true, true},
		{"the runtime itself could not be asked", fake.ProbeResult{Err: errBoom}, ProcessUnanswered, true, true},
	} {
		wantWrites := 0
		if !row.charged {
			wantWrites = 1
		}
		t.Run(row.name, func(t *testing.T) {
			h, dead := workingOverTheProcessItsRefusedRelaunchKept(t)
			before := h.store.load(h.token)
			if !before.DeathCharged {
				t.Fatal("the stored claim reports no death charged before the read, want the charge its death wrote")
			}
			writes := len(h.store.history())
			probes := len(h.calls("Probe"))
			h.rt.ScriptProbe(row.probe)

			got := h.m.ReadProcess(h.ctx)

			if got != row.want {
				t.Fatalf("the read of the claim's process answered %q, want %q", got, row.want)
			}
			if read := h.wantCalls("Probe", probes+1)[probes]; read.Locator != dead {
				t.Errorf("the runtime was asked about %+v, want the process the claim records, %+v", read.Locator, dead)
			}
			if c := h.claim(); c.ProcessGone != row.gone || c.DeathCharged != row.charged {
				t.Errorf("the claim reports ProcessGone %v and DeathCharged %v after the read, want %v and %v",
					c.ProcessGone, c.DeathCharged, row.gone, row.charged)
			}
			if got := len(h.store.history()) - writes; got != wantWrites {
				t.Errorf("the read wrote the claim %d times, want %d", got, wantWrites)
			}
			want := before
			if wantWrites == 1 {
				want = StoredClaim(h.claim())
				want.Step = before.Step
			}
			stored := h.store.load(h.token)
			if wantWrites == 1 && stored.DeathCharged {
				t.Errorf("the stored claim is still charged after the read found the process running, want the clear written")
			}
			if !reflect.DeepEqual(StoredClaim(stored), StoredClaim(want)) {
				t.Errorf("the stored claim is %+v after the read, want %+v", stored, want)
			}
			h.wantState(StateWorking)
			if c := h.claim(); c.Locator == nil || *c.Locator != dead {
				t.Errorf("the claim records %+v after the read, want the process it recorded, %+v", c.Locator, dead)
			}
			h.wantCalls("Spawn", 1)
			h.wantCalls("Resume", 0)
			h.wantCalls("Suspend", 0)
		})
	}
}

func TestAReadThatFindsTheProcessRunningWritesTheClearSoTheNextDeathAfterARestartIsCounted(t *testing.T) {
	t.Parallel()
	h, _ := workingOverTheProcessItsRefusedRelaunchKept(t)
	deaths := h.claim().Budgets.Deaths
	if !h.store.load(h.token).DeathCharged {
		t.Fatal("the stored claim reports no death charged before the read, want the charge its death wrote")
	}
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
	if got := h.m.ReadProcess(h.ctx); got != ProcessRuns {
		t.Fatalf("the read answered %q, want %q", got, ProcessRuns)
	}
	if h.store.load(h.token).DeathCharged {
		t.Fatal("the stored claim is still charged after the read found the process running, want the clear written")
	}

	h.restart()
	if h.claim().DeathCharged {
		t.Fatal("the restored claim reports a death charged, want the clear the read wrote")
	}
	h.observe(runtime.Gone)

	if got := h.claim().Budgets.Deaths; got != deaths+1 {
		t.Errorf("the claim counts %d deaths after the process died again, want %d: the death after the restart goes uncounted", got, deaths+1)
	}
}

func TestAReadsClearThatWasNotWrittenSaysWhy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopped bool
	}{
		{name: "the store broke the connection"},
		{name: "the daemon's stop cut the write short", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := workingOverTheProcessItsRefusedRelaunchKept(t)
			if tc.stopped {
				h.stopIn("PutClaim")
			} else {
				h.store.fail("PutClaim", brokenConnection())
			}
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
			if got := h.m.ReadProcess(h.ctx); got != ProcessRuns {
				t.Fatalf("the read answered %q, want %q", got, ProcessRuns)
			}
			if h.m.owedWrite == nil {
				t.Fatal("the write that did not land left no mark")
			}
			wantStoreFailureLine(t, h, clearUnwritten, slog.LevelError, tc.stopped)
		})
	}
}

func TestReadProcessAsksNothingOfAClaimWithNoProcessOrADeadProcessAParkedLaunchReplaces(t *testing.T) {
	t.Parallel()
	t.Run("a claim that records no process", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateSuspended)
		if c := h.claim(); c.Locator != nil {
			t.Fatalf("the suspended claim records %+v, want the process it let go", c.Locator)
		}
		probes := len(h.calls("Probe"))
		h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

		if got := h.m.ReadProcess(h.ctx); got != ProcessNotRecorded {
			t.Fatalf("the read of a claim that records no process answered %q, want %q", got, ProcessNotRecorded)
		}
		h.wantCalls("Probe", probes)
		if h.claim().ProcessGone {
			t.Error("the claim reports its process gone, want nothing recorded of a process it does not have")
		}
	})

	t.Run("a dead process a parked launch replaces", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.reach(StateWorking)
		dead := h.locator()
		queueAhead(h, 1)
		h.observe(runtime.Gone)
		waiting := h.wantWaitingWake(WakeLaunch)
		probes := len(h.calls("Probe"))
		h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})

		if got := h.m.ReadProcess(h.ctx); got != ProcessReplacedByLaunch {
			t.Fatalf("the read of a claim whose launch waits over its process answered %q, want %q", got, ProcessReplacedByLaunch)
		}
		h.wantCalls("Probe", probes)
		if !h.claim().ProcessGone {
			t.Error("the claim reports nothing of its process, want the gone verdict the park kept")
		}
		if c := h.claim(); c.Locator == nil || *c.Locator != dead {
			t.Errorf("the claim records %+v, want the dead process the park kept, %+v", c.Locator, dead)
		}
		h.wantWakeDueAt(waiting)
	})
}

func workingOverADeadProcessTheTakeBackMissed(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateWorking)
	dead := h.locator()
	h.store.fail("PutDelivery", errBoom)

	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
		t.Fatal("the death was judged whole, want the take-back the store would not write")
	}
	h.store.fail("PutDelivery", nil)

	h.wantState(StateWorking)
	h.wantBudgets(Budgets{})
	if c := h.claim(); c.Locator == nil || *c.Locator != dead || !c.ProcessGone {
		t.Fatalf("the claim records %+v with ProcessGone %v, want the dead process it kept, %+v, reported gone",
			c.Locator, c.ProcessGone, dead)
	}
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task of the dead turn still confirmed: its take-back was not written", p)
	}
	return h, dead
}

func TestASuspendOverADeadProcessLandsWhereItArrives(t *testing.T) {
	t.Parallel()
	h, dead := workingOverADeadProcessTheTakeBackMissed(t)
	held := h.pending().ID

	err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
		By: SuspendedByOperator, NeverHold: true})

	if err != nil {
		t.Fatalf("the suspension of a claim over a dead process returned %v, want it landed", err)
	}
	h.wantState(StateSuspended)
	c := h.claim()
	if c.Locator != nil || c.SuspensionHeld || c.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the suspended claim is %+v, want its process let go, nothing held, and the operator named as the source", c)
	}
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != dead {
		t.Errorf("the runtime was asked to stop %+v, want the dead process the claim recorded, %+v", suspend.Locator, dead)
	}
	if p := h.pending(); p.ID != held || !p.ConfirmedAt.IsZero() || !p.Interrupted {
		t.Errorf("the claim holds %+v, want the task %s of the dead turn back under its id, unconfirmed and marked interrupted", p, held)
	}
	h.wantBudgets(Budgets{})
	h.wantCalls("Spawn", 1)
	h.wantCalls("Resume", 0)
	if stored := h.store.load(testToken); stored.State != StateSuspended {
		t.Errorf("the stored claim is %s, want the suspension written", stored.State)
	}
}

func TestASuspendOverADeadProcessAfterARestartLandsOnceTheReadFindsItGone(t *testing.T) {
	t.Parallel()
	h, dead := workingOverADeadProcessTheTakeBackMissed(t)
	h.restart()

	h.wantState(StateWorking)
	if h.claim().ProcessGone {
		t.Fatal("the restored claim reports its process gone, want the restart to have forgotten the report")
	}
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
		t.Fatalf("the read of the restored claim's process answered %q, want %q", got, ProcessGone)
	}

	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
		By: SuspendedByOperator, NeverHold: true}); err != nil {
		t.Fatalf("the suspension of the restored claim returned %v, want it landed", err)
	}

	h.wantState(StateSuspended)
	if c := h.claim(); c.Locator != nil || c.SuspensionHeld {
		t.Fatalf("the suspended claim is %+v, want its process let go and nothing held", c)
	}
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != dead {
		t.Errorf("the runtime was asked to stop %+v, want the dead process the claim recorded, %+v", suspend.Locator, dead)
	}
	if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.Interrupted {
		t.Errorf("the claim holds %+v, want the task of the dead turn back unconfirmed and marked interrupted", p)
	}
	h.wantBudgets(Budgets{})
}

func TestASuspendOverAProcessTheReadFoundGoneStopsTheDeadSessionAndKeepsTheEndsNote(t *testing.T) {
	t.Parallel()
	for _, window := range []struct {
		name    string
		restart bool
	}{
		{"before any sweep reported the death", false},
		{"after a restart forgot the report", true},
	} {
		for _, verdict := range []struct {
			name        string
			outOfMemory bool
		}{
			{"the process is gone", false},
			{"the pod ran out of memory", true},
		} {
			t.Run(window.name+": "+verdict.name, func(t *testing.T) {
				h, stopped := sessionStops(t)
				h.reach(StateWorking)
				if window.restart {
					h.restart()
				}
				h.wantState(StateWorking)
				held := h.pending()
				if held.ConfirmedAt.IsZero() || held.Interrupted {
					t.Fatalf("the claim holds %+v, want the task of a turn in flight, confirmed", held)
				}
				if len(*stopped) != 0 {
					t.Fatalf("stopped sessions %v before the read, want none: no death has been judged", *stopped)
				}
				h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone, OutOfMemory: verdict.outOfMemory})
				if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
					t.Fatalf("the read of the claim's process answered %q, want %q", got, ProcessGone)
				}

				if err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
					By: SuspendedByOperator, NeverHold: true}); err != nil {
					t.Fatalf("the suspension over the process the read found gone returned %v, want it landed", err)
				}

				h.wantState(StateSuspended)
				if !slices.Equal(*stopped, []string{session}) {
					t.Errorf("stopped sessions %v, want the dead process's own session once", *stopped)
				}
				p := h.pending()
				if p.ID != held.ID || !p.ConfirmedAt.IsZero() || !p.Interrupted || p.OutOfMemory != verdict.outOfMemory {
					t.Errorf("the claim holds %+v, want the dead turn's task back under its id, unconfirmed, interrupted and marked out of memory %v",
						p, verdict.outOfMemory)
				}
				read := runtime.Observation{Kind: runtime.Gone}
				cause := deathCause(read)
				if c := h.claim().LastDeathCause; c != cause {
					t.Errorf("the claim records its last death as %q, want the read's own account %q", c, cause)
				}
				ended := h.claim().EndedWork
				if ended.Cause != endDied(read) || !ended.Turn || !ended.TaskTurn || !ended.Tells() {
					t.Errorf("the claim records the let-go's end as %+v, want the read's death %q, with the dead turn and its task, untold",
						ended, endDied(read))
				}
				want := relaunchSentence(ended, true) + "\n\n" + held.Task
				if verdict.outOfMemory {
					want = relaunchSentence(ended, true) + "\n\n" + outOfMemoryTask + held.Task
				}
				prefix, body, _ := p.message(h.claim())
				if got := prefix + body; got != want {
					t.Errorf("the task taken back is sent as %q, want %q", got, want)
				}
				if stored := h.store.load(testToken).Pending; stored == nil || stored.OutOfMemory != verdict.outOfMemory {
					t.Errorf("the stored task is %+v, want it marked out of memory %v", stored, verdict.outOfMemory)
				}
				h.wantBudgets(Budgets{})
			})
		}
	}
}

func TestBootBudgetASuspensionSentWithSessionNotHeldOverAProcessTheReadFoundGoneAsksNoHoldAndSendsNoStop(t *testing.T) {
	t.Parallel()
	h, stopped := sessionStops(t)
	h.reach(StateWorking)
	asks := restartCountingHolds(h, stopped)
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
		t.Fatalf("the read of the restored claim's process answered %q, want %q", got, ProcessGone)
	}

	if err := h.handle(SuspendSessionNotHeld(h.token, notHeldReason)); err != nil {
		t.Fatalf("the boot's suspension over the process the read found gone returned %v, want it landed", err)
	}

	h.wantState(StateSuspended)
	if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.Interrupted {
		t.Errorf("the claim holds %+v, want the dead turn's task back unconfirmed and interrupted, as a suspension over a dead process leaves it", p)
	}
	wantNoHoldAskedNorStop(t, h, asks(), *stopped)
}

func TestASuspendOverADeadProcessWhoseTakeBackTheStoreRefusesSendsNoStop(t *testing.T) {
	t.Parallel()
	for _, tc := range claimWriteFailures() {
		t.Run(tc.name, func(t *testing.T) {
			h, stopped := sessionStops(t)
			h.reach(StateReady)
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone,
				At: h.clock.Now(), Detail: "pod legion-legion-209 (uid 8fdd52cc) ended: OOMKilled"}})
			h.relaunched()
			h.advance(time.Minute)
			h.reach(StateWorking)
			*stopped = (*stopped)[:0]
			held := h.pending()
			cause, at := h.claim().LastDeathCause, h.claim().LastDeathAt
			if cause == "" || at.IsZero() || !at.Before(h.clock.Now()) {
				t.Fatalf("the relaunched claim records its last death as %q at %v, want the first death's cause at a time before the clock's %v",
					cause, at, h.clock.Now())
			}
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
				t.Fatalf("the read of the claim's process answered %q, want %q", got, ProcessGone)
			}
			gone := deathCause(runtime.Observation{Kind: runtime.Gone})
			if cause == gone {
				t.Fatalf("the claim already records its last death as %q, the cause the read finds, so its restore would show nothing", cause)
			}
			h.store.fail("PutDelivery", tc.err)

			err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
				By: SuspendedByOperator, NeverHold: true})

			if !errors.Is(err, tc.err) {
				t.Fatalf("the suspension whose take-back the store did not take returned %v, want the store's error", err)
			}
			if len(*stopped) != 0 {
				t.Errorf("stopped sessions %v after the failed take-back, want none: nothing was stopped", *stopped)
			}
			h.wantState(StateWorking)
			h.wantCalls("Suspend", 0)
			if p := h.pending(); p.ID != held.ID || p.ConfirmedAt.IsZero() || p.Interrupted {
				t.Errorf("the claim holds %+v, want the dead turn's task as it stood, %+v", p, held)
			}
			wantCause, wantAt := cause, at
			if tc.owed {
				wantCause, wantAt = gone, h.clock.Now()
			}
			if c := h.claim(); c.LastDeathCause != wantCause || !c.LastDeathAt.Equal(wantAt) {
				t.Errorf("the claim records its last death as %q at %v after the failed take-back, want %q at %v",
					c.LastDeathCause, c.LastDeathAt, wantCause, wantAt)
			}
			h.m.mu.Lock()
			owed := h.m.owedWrite != nil
			h.m.mu.Unlock()
			if owed != tc.owed {
				t.Errorf("the claim write is owed = %t after the failed take-back, want %t", owed, tc.owed)
			}

			h.store.fail("PutDelivery", nil)
			if !tc.owed {
				h.advance(testProbe)
				h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
					t.Fatalf("the read of the rebuilt claim's process answered %q, want %q", got, ProcessGone)
				}
			}
			if err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
				By: SuspendedByOperator, NeverHold: true}); err != nil {
				t.Fatalf("the suspension asked again once the store answers returned %v, want it landed", err)
			}
			h.wantState(StateSuspended)
			if !slices.Equal(*stopped, []string{session}) {
				t.Errorf("stopped sessions %v, want the dead process's own session once", *stopped)
			}
			if c := h.claim(); c.LastDeathCause != gone || !c.LastDeathAt.Equal(h.clock.Now()) {
				t.Errorf("the suspended claim records its last death as %q at %v, want the read's own account %q at the daemon's clock, %v",
					c.LastDeathCause, c.LastDeathAt, gone, h.clock.Now())
			}
			if stored := h.store.load(testToken); stored.LastDeathCause != gone || !stored.LastDeathAt.Equal(h.clock.Now()) {
				t.Errorf("the stored claim records its last death as %q at %v, want %q at %v", stored.LastDeathCause, stored.LastDeathAt, gone, h.clock.Now())
			}
		})
	}
}

func TestASuspendIsHeldOverALiveTurnWhereADeadProcessWouldLandIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
	if got := h.m.ReadProcess(h.ctx); got != ProcessRuns {
		t.Fatalf("the read of a live claim's process answered %q, want %q", got, ProcessRuns)
	}

	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "LEGION-209 left implementing",
		By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the suspension of a claim in a turn returned %v, want ErrSuspendHeld", err)
	}
	h.wantState(StateWorking)
	h.wantCalls("Suspend", 0)
	if c := h.claim(); !c.SuspensionHeld {
		t.Fatalf("the claim is %+v, want the suspension held for the turn's end", c)
	}

	var refused *RefusedError
	err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
		By: SuspendedByOperator, NeverHold: true})

	if !errors.As(err, &refused) || refused.State != StateWorking {
		t.Fatalf("the suspension that may not be held returned %v, want a refusal naming %s", err, StateWorking)
	}
	h.wantState(StateWorking)
	h.wantCalls("Suspend", 0)
	if c := h.claim(); c.SuspensionHeldBy != SuspendedByDaemon {
		t.Fatalf("the claim is %+v, want the daemon's hold untouched by the refusal", c)
	}
}

func TestASuspendIsHeldForACompactionOrAParkedLaunchOverADeadProcess(t *testing.T) {
	t.Parallel()
	t.Run("a session in a compaction", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.must(RequestCompact{Claim: testToken})
		h.wantState(StateWorking)
		h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

		if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
			t.Fatalf("the read of the compacting claim's process answered %q, want %q", got, ProcessGone)
		}
		if c := h.claim(); !c.ProcessGone || !c.Compacting {
			t.Fatalf("the claim is %+v, want the gone verdict recorded and the compaction still in flight", c)
		}

		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "LEGION-209 left implementing",
			By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the suspension of a claim in a compaction returned %v, want ErrSuspendHeld", err)
		}
		h.wantState(StateWorking)
		h.wantCalls("Suspend", 0)
		if c := h.claim(); !c.SuspensionHeld {
			t.Fatalf("the claim is %+v, want the suspension held for the compaction's end", c)
		}
	})

	t.Run("a parked launch over the dead process", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.reach(StateWorking)
		dead := h.locator()
		queueAhead(h, 1)
		h.observe(runtime.Gone)
		waiting := h.wantWaitingWake(WakeLaunch)

		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "LEGION-209 left implementing",
			By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the suspension of a claim whose launch waits over its process returned %v, want ErrSuspendHeld", err)
		}
		h.wantState(StateWorking)
		h.wantCalls("Suspend", 0)
		if c := h.claim(); !c.SuspensionHeld || c.Locator == nil || *c.Locator != dead {
			t.Fatalf("the claim is %+v, want the suspension held over the dead process the park kept, %+v", c, dead)
		}
		h.wantWakeDueAt(waiting)
	})
}
