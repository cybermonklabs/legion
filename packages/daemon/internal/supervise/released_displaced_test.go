package supervise

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func newReleaseHarness(t *testing.T, c Claim, tune func(*Deps)) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.token = c.Token
	h.deps.ReleaseWithoutWorkReady = func(context.Context) (bool, string) { return true, "ok" }
	if tune != nil {
		tune(&h.deps)
	}
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func wantDecisionRecord(t *testing.T, h *harness, wantEnd, wantDecision string, wantAttrs map[string]string) {
	t.Helper()
	got := h.records.of(unchargedEndDecisionLine)
	if len(got) != 1 {
		t.Fatalf("%q logged %d times, want 1", unchargedEndDecisionLine, len(got))
	}
	r := got[0]
	checks := map[string]string{
		"end":      wantEnd,
		"decision": wantDecision,
	}
	for k, v := range wantAttrs {
		checks[k] = v
	}
	for _, required := range []string{
		"issue", "end", "hasTask", "messageMarked", "waitingSuspension",
		"waitingSuspensionBy", "controller", "recoveryPrerequisites", "prerequisiteReason", "decision",
	} {
		if _, ok := r.attr(required); !ok {
			t.Errorf("%q is missing required input %q", unchargedEndDecisionLine, required)
		}
	}
	for k, want := range checks {
		val, ok := r.attr(k)
		if !ok || val.String() != want {
			t.Errorf("%q attr %s = %v (present %t), want %q", unchargedEndDecisionLine, k, val, ok, want)
		}
	}
}

func TestUnchargedEndWithoutWorkReleasesAndKeepsEndedWork(t *testing.T) {
	for _, tc := range []struct {
		name      string
		obs       func(loc runtime.Locator, at time.Time) runtime.Observation
		wantEnd   string
		wantCause string
		displaced bool
		outside   bool
	}{
		{
			name: "displaced",
			obs: func(loc runtime.Locator, at time.Time) runtime.Observation {
				return runtime.Observation{Locator: loc, Kind: runtime.Gone, At: at, Displaced: true}
			},
			wantEnd:   "displaced",
			wantCause: endDisplaced,
			displaced: true,
		},
		{
			name: "ended_from_outside",
			obs: func(loc runtime.Locator, at time.Time) runtime.Observation {
				return runtime.Observation{Locator: loc, Kind: runtime.Gone, At: at, EndReading: runtime.PodEndNotOurs}
			},
			wantEnd:   "ended_from_outside",
			wantCause: endFromOutside,
			outside:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := queuedClaim()
			h := newReleaseHarness(t, fixture, nil)
			h.reach(StateIdle)
			h.reportActivity("subagent")
			loc := h.locator()

			h.must(RuntimeObservation{Observation: tc.obs(loc, h.clock.Now())})

			h.wantState(StateSuspended)
			h.wantBudgets(Budgets{})
			h.wantCalls("Spawn", 1)
			h.wantCalls("Resume", 0)
			c := h.claim()
			if c.SuspendedBy != SuspendedByReleased || c.Locator != nil {
				t.Fatalf("claim = %+v, want suspended by released with no locator", c)
			}
			if c.EndedWork.Cause != tc.wantCause || c.EndedWork.Displaced != tc.displaced || c.EndedWork.FromOutside != tc.outside || !c.EndedWork.Background {
				t.Fatalf("EndedWork = %+v, want cause %q displaced=%t outside=%t background=true", c.EndedWork, tc.wantCause, tc.displaced, tc.outside)
			}
			if lines := h.records.of(continuedFromOutsideLine); len(lines) != 0 {
				t.Fatalf("logged %q %d times on a release, want 0", continuedFromOutsideLine, len(lines))
			}
			wantDecisionRecord(t, h, tc.wantEnd, "released", map[string]string{
				"issue":                 fixture.Issue,
				"hasTask":               "false",
				"messageMarked":         "false",
				"waitingSuspension":     "false",
				"controller":            "false",
				"recoveryPrerequisites": "true",
				"prerequisiteReason":    "ok",
			})
		})
	}
}

func TestUnchargedEndWithWorkHeldSuspensionControllerOrFailedPrereqs(t *testing.T) {
	t.Run("pending task relaunches uncharged", func(t *testing.T) {
		h := newReleaseHarness(t, queuedClaim(), nil)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "finish the slice"})
		// Leave the task unconfirmed (before StreamTurnStart).
		h.observeDisplaced(runtime.Gone)

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		h.wantCalls("Resume", 1)
		wantDecisionRecord(t, h, "displaced", "relaunched", map[string]string{
			"hasTask":               "true",
			"messageMarked":         "false",
			"recoveryPrerequisites": "true",
		})
	})

	t.Run("cut-off turn takes task back before deciding work", func(t *testing.T) {
		h := newReleaseHarness(t, queuedClaim(), nil)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "mid-turn work"})
		h.must(StreamTurnStart{Claim: h.token})
		sent := h.wantPrompts(1)[0].DeliveryID

		h.observeDisplaced(runtime.Gone)

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		h.wantCalls("Resume", 1)
		p := h.pending()
		if !p.Interrupted || !p.ConfirmedAt.IsZero() || p.ID == sent {
			t.Fatalf("pending = %+v, want task taken back unconfirmed and interrupted", p)
		}
		wantDecisionRecord(t, h, "displaced", "relaunched", map[string]string{
			"hasTask": "true",
		})
	})

	t.Run("message mark relaunches uncharged", func(t *testing.T) {
		h := newReleaseHarness(t, queuedClaim(), nil)
		h.reach(StateReady)
		h.must(MessageMarked{Claim: h.token, At: h.clock.Now().Add(time.Second)})

		h.observeDisplaced(runtime.Gone)

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		h.wantCalls("Resume", 1)
		wantDecisionRecord(t, h, "displaced", "relaunched", map[string]string{
			"hasTask":       "false",
			"messageMarked": "true",
		})
	})

	t.Run("held controller suspension keeps controller source", func(t *testing.T) {
		h := newReleaseHarness(t, queuedClaim(), nil)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "in turn"})
		h.must(StreamTurnStart{Claim: h.token})
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByController, Reason: "controller pause"}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("hold controller suspension = %v, want ErrSuspendHeld", err)
		}

		h.observeDisplaced(runtime.Gone)

		h.wantState(StateSuspended)
		h.wantBudgets(Budgets{})
		h.wantCalls("Resume", 0)
		if by := h.claim().SuspendedBy; by != SuspendedByController {
			t.Fatalf("suspendedBy = %q, want %q", by, SuspendedByController)
		}
		wantDecisionRecord(t, h, "displaced", "suspended", map[string]string{
			"waitingSuspension":   "true",
			"waitingSuspensionBy": string(SuspendedByController),
			"suspendedBy":         string(SuspendedByController),
		})
	})

	t.Run("controller claim relaunches uncharged", func(t *testing.T) {
		ctrl := Claim{
			Token:   claim.ControllerToken("legion"),
			Project: "legion",
			Role:    claim.RoleController,
			State:   StateQueued,
		}
		h := newReleaseHarness(t, ctrl, nil)
		h.reach(StateReady)

		h.observeDisplaced(runtime.Gone)

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		h.wantCalls("Resume", 1)
		wantDecisionRecord(t, h, "displaced", "relaunched", map[string]string{
			"controller": "true",
		})
	})

	t.Run("failed prerequisite relaunches uncharged and logs reason", func(t *testing.T) {
		h := newReleaseHarness(t, queuedClaim(), func(d *Deps) {
			d.ReleaseWithoutWorkReady = func(context.Context) (bool, string) {
				return false, "listener_freshness_expired"
			}
		})
		h.reach(StateReady)

		h.observeDisplaced(runtime.Gone)

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		h.wantCalls("Resume", 1)
		wantDecisionRecord(t, h, "displaced", "relaunched", map[string]string{
			"recoveryPrerequisites": "false",
			"prerequisiteReason":    "listener_freshness_expired",
		})
	})
}

func TestRecordedEndReplayAndMessageMarkedWakeReleasedClaim(t *testing.T) {
	t.Run("boot replay releases recorded outside end with no work and leaves pacing place", func(t *testing.T) {
		h := pacedHarness(t, wakeRate, func(d *Deps) {
			d.ReleaseWithoutWorkReady = func(context.Context) (bool, string) { return true, "ok" }
		})
		h.reach(StateReady)
		loc := h.locator()
		c := h.claim()
		c.DeathCharged = true
		c.EndedWork = EndedWork{At: h.clock.Now(), Cause: endFromOutside, FromOutside: true, Generation: c.Generation, Told: true}
		if err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.restart()

		// Spend burst with another claim so recorded.Place is queued in pacing.
		other := h.machineFor(wakeClaim(secondToken, StateQueued))
		h.mustPostTo(other, RequestSpawn{Claim: secondToken})
		place := h.deps.WakePace.Pacer.Join(WakeQueue(&c))

		h.must(RecordedDeath{Claim: h.token, Generation: c.Generation, Place: place})

		h.wantState(StateSuspended)
		if got := h.claim(); got.SuspendedBy != SuspendedByReleased || got.Locator != nil || got.DeathCharged {
			t.Fatalf("after replay: %+v, want suspended released with nil locator and DeathCharged=false (prev loc %v)", got, loc)
		}
		h.wantCalls("Resume", 0)
		wantDecisionRecord(t, h, "recorded_end_from_outside", "released", map[string]string{
			"hasTask":               "false",
			"messageMarked":         "false",
			"recoveryPrerequisites": "true",
		})
	})

	t.Run("message mark on a released claim wakes it into the message queue", func(t *testing.T) {
		h := pacedHarness(t, wakeRate, func(d *Deps) {
			d.ReleaseWithoutWorkReady = func(context.Context) (bool, string) { return true, "ok" }
		})
		h.reach(StateReady)
		h.observeDisplaced(runtime.Gone)
		h.wantState(StateSuspended)
		h.wantCalls("Resume", 0)

		// Spend burst so the wake queues and we verify queue=message.
		other := h.machineFor(wakeClaim(secondToken, StateQueued))
		h.mustPostTo(other, RequestSpawn{Claim: secondToken})

		h.must(MessageMarked{Claim: h.token, At: h.clock.Now().Add(time.Second)})
		h.wantState(StateLaunching)
		h.clock.Advance(wakeInterval + wakePart)
		h.m.Wait()
		h.wantCalls("Resume", 1)
		h.wantWakeLine(h.token, "queue=message")
	})

	t.Run("concurrent mark returned by ReleaseWithoutWorkTx wakes immediately", func(t *testing.T) {
		var h *harness
		h = newReleaseHarness(t, queuedClaim(), func(d *Deps) {
			d.ReleaseWithoutWorkTx = func(ctx context.Context, c Claim) (time.Time, error) {
				if err := h.store.PutClaim(ctx, c); err != nil {
					return time.Time{}, err
				}
				return h.clock.Now().Add(time.Second), nil
			}
		})
		h.reach(StateReady)
		h.observeDisplaced(runtime.Gone)

		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
	})
}

// A claim the machine released with no work, whose message wake the store refused at its
// admission, is read again released with the listener's mark standing. Nothing else owes that
// mark its wake: the rebuild drops the owed wake, the failed wake owes none again while the
// refusal stands, and no message comes again. So the read owes it, and the claim resumes once,
// at the end of the window the refused write opened.
func TestARereadOfAReleasedMarkedClaimOwesItsWakeAfterTheWindow(t *testing.T) {
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.ReleaseWithoutWorkReady = func(context.Context) (bool, string) { return true, "ok" }
	})
	h.reach(StateReady)
	h.observeDisplaced(runtime.Gone)
	h.wantCalls("Resume", 0)
	if c := h.claim(); !c.Released() || c.Locator != nil || HoldsTask(c.Pending) {
		t.Fatalf("after the displacement the claim = %+v, want it released with no process or task", c)
	}

	// The listener's report writes the mark on the row before it posts MessageMarked; no claim
	// write of the machine sets it (Claim.MessageMarkAt), so the read after the refusal finds it.
	row := h.store.load(h.token)
	row.MessageMarkAt = h.clock.Now().Add(time.Second)
	if err := h.store.PutClaim(h.ctx, row); err != nil {
		t.Fatal(err)
	}
	mark, reads := s.mark(), s.readCount()
	s.refuseCalls("AdmitClaim")

	if err := h.handle(MessageMarked{Claim: h.token, At: row.MessageMarkAt}); !errors.Is(err, s.err) {
		t.Fatalf("the message wake returned %v, want the store's refusal", err)
	}

	s.wantOneRefusalLast(t, mark, "AdmitClaim")
	s.refuseWhere(nil)
	if got := s.readCount() - reads; got != 1 {
		t.Fatalf("the refused message wake read the row %d times, want once", got)
	}
	wantStoreLines(t, h, RereadLine, "AdmitClaim", 1)
	if c := h.claim(); !c.Released() || !c.MessageMarked() || !c.MessageMarkAt.Equal(row.MessageMarkAt) {
		t.Fatalf("after the reread the claim = %s by %s marked at %s, want it released with the listener's mark standing at %s",
			c.State, c.SuspendedBy, c.MessageMarkAt, row.MessageMarkAt)
	}
	h.wantCalls("Resume", 0)

	// No further message or request arrives. The reread owes the wake, but its admission
	// must wait until the refused write's window ends.
	h.advance(testProbe - time.Nanosecond)
	h.wantCalls("Resume", 0)
	h.advance(time.Second)
	if got := len(h.rt.CallsOf("Resume")); got != 1 {
		t.Fatalf("the released claim read again after its refused message wake resumed %d times after the writes window, want once", got)
	}
	h.wantState(StateLaunching)
}

// releaseTransaction is the daemon's release transaction as a double (Deps.ReleaseWithoutWorkTx):
// it writes the claim, and the delivery the claim carries, as the plain write would, and records
// each call. What the daemon's transaction does beside the claim row
// (workflowRuntime.releaseWithoutWorkTx in internal/daemon), closing the role's stale open resume
// and arming its backstop unless a message mark stands, is the booted daemon's to prove
// (internal/daemon's TestABootedDaemonRepairsAFailedReleaseWithoutWorkThroughItsTransaction). The
// next fails calls fail with err instead, writing nothing. A call that lands answers mark, as the
// daemon answers a mark that a listener's report committed before the release locked the claim
// row. order is every store transaction the claim's writes made, in order: this one's, and a
// pause stop's that a test notes beside it (note).
type releaseTransaction struct {
	store *memStore
	mu    sync.Mutex
	calls []releaseCall
	order []string
	fails int
	err   error
	mark  time.Time
}

// releaseCall is one call of the release transaction: the claim it was handed, and whether it
// landed.
type releaseCall struct {
	claim  Claim
	landed bool
}

func (tx *releaseTransaction) ReleaseWithoutWorkTx(ctx context.Context, c Claim) (time.Time, error) {
	tx.mu.Lock()
	tx.order = append(tx.order, releaseWithoutWorkMethod)
	failing := tx.fails > 0
	if failing {
		tx.fails--
		tx.calls = append(tx.calls, releaseCall{claim: copyClaim(c)})
	}
	err, mark := tx.err, tx.mark
	tx.mu.Unlock()
	if failing {
		return time.Time{}, err
	}
	if c.Pending != nil {
		err = tx.store.PutClaimAndDelivery(ctx, StoredClaim(c), *c.Pending)
	} else {
		err = tx.store.PutClaim(ctx, c)
	}
	if err != nil {
		return time.Time{}, err
	}
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.calls = append(tx.calls, releaseCall{claim: copyClaim(c), landed: true})
	return mark, nil
}

// failNext makes the next n calls fail with err.
func (tx *releaseTransaction) failNext(n int, err error) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.fails, tx.err = n, err
}

// answerMark makes every later call that lands answer at, a message mark standing on the row.
func (tx *releaseTransaction) answerMark(at time.Time) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.mark = at
}

// note adds call, another store transaction of the claim's writes, to order.
func (tx *releaseTransaction) note(call string) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.order = append(tx.order, call)
}

// want is the release transaction asked exactly len(landed) times, each landed as given.
func (tx *releaseTransaction) want(t *testing.T, landed ...bool) []releaseCall {
	t.Helper()
	tx.mu.Lock()
	got := slices.Clone(tx.calls)
	tx.mu.Unlock()
	if len(got) != len(landed) {
		t.Fatalf("the release transaction was asked %d times (%+v), want %d", len(got), got, len(landed))
	}
	for i := range landed {
		if got[i].landed != landed[i] {
			t.Fatalf("release transaction call %d landed %v, want %v", i, got[i].landed, landed[i])
		}
	}
	return got
}

// madeInOrder is order as it stands.
func (tx *releaseTransaction) madeInOrder() []string {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	return slices.Clone(tx.order)
}

// wantStoreLines is exactly n records of message naming store as their store call, as the lines of
// an owed write and of its repair name it (owedWriteLine, repairedWriteLine).
func wantStoreLines(t *testing.T, h *harness, message, store string, n int) {
	t.Helper()
	got := 0
	for _, r := range h.records.of(message) {
		if v, ok := r.attr("store"); ok && v.String() == store {
			got++
		}
	}
	if got != n {
		t.Fatalf("%q naming store %s logged %d times, want %d", message, store, got, n)
	}
}

// parkWriteFails is the harness's store with every write of one claim as launching failing owed
// once failing is set: the write of a launch the wake pacing parks (waitOnMachine), which leaves
// that launch waiting with its write owed. Every other write, the admission's among them, is the
// store's own.
type parkWriteFails struct {
	*memStore
	token   claim.Token
	failing *atomic.Bool
}

func (s parkWriteFails) PutClaim(ctx context.Context, c Claim) error {
	if c.Token == s.token && c.State == StateLaunching && s.failing.Load() {
		return brokenConnection()
	}
	return s.memStore.PutClaim(ctx, c)
}

// owedNow is a copy of the write the machine owes, read under the machine's lock, nil for none.
func (h *harness) owedNow() *owedClaimWrite {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if h.m.owedWrite == nil {
		return nil
	}
	owed := *h.m.owedWrite
	return &owed
}

// A release of a claim with no work whose own transaction the store did not take is owed whole:
// the claim's next decision makes that transaction, never the plain claim write that records the
// release alone. A mark the repaired transaction finds wakes the claim, as it does at the
// release's own write. An owed pause stop goes through its own transaction first, and the
// release's after it. A claim that another suspension takes over before the repair lands owes the
// release no more. Nothing else follows a release, so the machine retries it itself at the probe
// interval; a release that lands in a section that may not change the claim's state leaves the
// wake of the mark it finds to the timer the section's end arms; a launch that goes ahead, though
// still waiting in the pacing, replaces the release for good; and a wake the store failed is tried
// again at the probe interval.
func TestAnOwedReleaseWithoutWorkIsMadeThroughItsOwnTransaction(t *testing.T) {
	// released fails the release's transaction failures times and answers the release's decision,
	// which fails while the transaction does; the machine holds the claim released all the same.
	released := func(t *testing.T, failures int) (*harness, *releaseTransaction, runtime.Locator) {
		t.Helper()
		tx := &releaseTransaction{}
		h := newReleaseHarness(t, queuedClaim(), func(d *Deps) { d.ReleaseWithoutWorkTx = tx.ReleaseWithoutWorkTx })
		tx.store = h.store
		h.reach(StateIdle)
		loc := h.locator()
		tx.failNext(failures, brokenConnection())
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}); err == nil {
			t.Fatal("the release whose transaction the store did not take answered no error")
		}
		if c := h.claim(); !c.Released() || c.Locator != nil {
			t.Fatalf("the claim after the failed release = %s by %s with locator %+v, want it released with none", c.State, c.SuspendedBy, c.Locator)
		}
		if row := h.store.load(h.token); row.Released() || row.Locator == nil {
			t.Fatalf("the row after the failed release = %s by %s with locator %+v, want the claim as it stood before", row.State, row.SuspendedBy, row.Locator)
		}
		wantStoreLines(t, h, owedWriteLine, releaseWithoutWorkMethod, 1)
		if owed := h.owedNow(); owed == nil || !owed.release {
			t.Fatalf("the machine owes %+v after the failed release, want the release's transaction", owed)
		}
		return h, tx, loc
	}
	// late is a late report of the process the release let go: the claim's next decision, which
	// the fence drops once the repair at its head has run.
	late := func(h *harness, loc runtime.Locator) RuntimeObservation {
		return RuntimeObservation{Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, At: h.clock.Now()}}
	}

	t.Run("the repair makes the release transaction", func(t *testing.T) {
		h, tx, loc := released(t, 1)

		h.must(late(h, loc))

		calls := tx.want(t, false, true)
		if c := calls[1]; !c.claim.Released() || c.claim.Locator != nil {
			t.Fatalf("the repair's release transaction = %+v, want the released claim with no locator", c)
		}
		if row := h.store.load(h.token); !row.Released() || row.Locator != nil {
			t.Fatalf("the row after the repair = %s by %s with locator %+v, want it released with none", row.State, row.SuspendedBy, row.Locator)
		}
		wantStoreLines(t, h, repairedWriteLine, releaseWithoutWorkMethod, 1)
		wantStoreLines(t, h, repairedWriteLine, "PutClaim", 0)
		if owed := h.owedNow(); owed != nil {
			t.Fatalf("the machine still owes %+v after the repair landed", owed)
		}
		h.wantState(StateSuspended)
		h.wantCalls("Resume", 0)
	})

	t.Run("a mark the repaired transaction finds wakes the claim", func(t *testing.T) {
		h, tx, loc := released(t, 1)
		// A listener's report marks the claim's row while the release is owed, so the repaired
		// transaction reads that mark under the claim row's lock.
		tx.answerMark(h.clock.Now().Add(time.Second))

		h.must(late(h, loc))

		if c := tx.want(t, false, true)[1]; !c.claim.Released() {
			t.Fatalf("the repair's release transaction = %+v, want the released claim", c)
		}
		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
	})

	t.Run("an owed pause stop goes first and the release transaction after it", func(t *testing.T) {
		tx, stops := &releaseTransaction{}, &stopTransaction{}
		h := newReleaseHarness(t, queuedClaim(), func(d *Deps) {
			d.ReleaseWithoutWorkTx = tx.ReleaseWithoutWorkTx
			d.PauseStopped = func(ctx context.Context, c Claim, stop PauseStop) error {
				tx.note("PauseStopped")
				return stops.PauseStopped(ctx, c, stop)
			}
		})
		tx.store, stops.store = h.store, h.store
		h.reach(StateIdle)
		// A pause stop is owed, as a daemon whose stop failed holds it; the repair at the head of
		// the release's decision fails it once more, so the release itself finds it owed.
		h.m.mu.Lock()
		h.m.owedWrite = &owedClaimWrite{stops: []PauseStop{{Pause: 7}}}
		h.m.mu.Unlock()
		stops.failNext(1, brokenConnection())

		h.observeDisplaced(runtime.Gone)

		stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7}}, stopCall{stop: PauseStop{Pause: 7}, landed: true})
		if c := tx.want(t, true)[0]; !c.claim.Released() {
			t.Fatalf("the release transaction = %+v, want the released claim", c)
		}
		if order, want := tx.madeInOrder(), []string{"PauseStopped", "PauseStopped", releaseWithoutWorkMethod}; !slices.Equal(order, want) {
			t.Fatalf("the claim's writes went through %v, want %v", order, want)
		}
		if row := h.store.load(h.token); !row.Released() || row.Locator != nil {
			t.Fatalf("the row after the release = %s by %s with locator %+v, want it released with none", row.State, row.SuspendedBy, row.Locator)
		}
		if owed := h.owedNow(); owed != nil {
			t.Fatalf("the machine still owes %+v after the stop and the release landed", owed)
		}
	})

	t.Run("a suspension that takes the claim over owes the release no more", func(t *testing.T) {
		h, tx, loc := released(t, 2)

		// The repair at the head of the operator's suspension fails again; the suspension takes
		// the claim over from the release and writes it with the plain claim write, which lands.
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "an operator holds the claim"})

		tx.want(t, false, false)
		if row := h.store.load(h.token); row.State != StateSuspended || row.SuspendedBy != SuspendedByOperator || row.Locator != nil {
			t.Fatalf("the row after the takeover = %s by %s with locator %+v, want it suspended by the operator with none", row.State, row.SuspendedBy, row.Locator)
		}
		wantStoreLines(t, h, repairedWriteLine, "PutClaim", 1)
		if owed := h.owedNow(); owed != nil {
			t.Fatalf("the machine still owes %+v after the takeover's write landed", owed)
		}

		h.must(late(h, loc))
		tx.want(t, false, false)
	})

	t.Run("an owed release is retried at the probe interval with no other event", func(t *testing.T) {
		h, tx, _ := released(t, 2)

		// Nothing reaches the claim: the release let its process go, so the retry is the
		// machine's own, at the probe interval, and it fails once more while the store is away.
		h.clock.Advance(testProbe)
		h.settle(h.m)
		tx.want(t, false, false)
		wantStoreLines(t, h, owedWriteLine, releaseWithoutWorkMethod, 2)
		if row := h.store.load(h.token); row.Released() {
			t.Fatalf("the row after the failed retry = %s by %s, want the claim as it stood before", row.State, row.SuspendedBy)
		}

		// The retry after it, a probe interval on, lands the release's own transaction.
		h.clock.Advance(testProbe)
		h.settle(h.m)
		if c := tx.want(t, false, false, true)[2]; !c.claim.Released() || c.claim.Locator != nil {
			t.Fatalf("the retry's release transaction = %+v, want the released claim with no locator", c)
		}
		if row := h.store.load(h.token); !row.Released() || row.Locator != nil {
			t.Fatalf("the row after the retry = %s by %s with locator %+v, want it released with none", row.State, row.SuspendedBy, row.Locator)
		}
		wantStoreLines(t, h, repairedWriteLine, releaseWithoutWorkMethod, 1)
		if owed := h.owedNow(); owed != nil {
			t.Fatalf("the machine still owes %+v after the retry landed", owed)
		}
		h.wantState(StateSuspended)
		h.wantCalls("Resume", 0)

		// Nothing is owed any more, so no retry comes.
		h.clock.Advance(testProbe)
		h.settle(h.m)
		tx.want(t, false, false, true)
	})

	t.Run("a release that lands later in a section drives the wake of the mark it finds", func(t *testing.T) {
		h, tx, _ := released(t, 1)
		// A listener's report marks the claim's row while the release is owed.
		tx.answerMark(h.clock.Now().Add(time.Second))

		// A section with no repair at its head writes the released claim: its write is the
		// release's own transaction, which lands there and finds the mark. The section may not
		// change the claim's state, so the wake waits for the timer the section's end arms.
		if err := h.m.Retree(h.ctx, "LEGION-300"); err != nil {
			t.Fatalf("re-point the released claim = %v", err)
		}
		if c := tx.want(t, false, true)[1]; !c.claim.Released() {
			t.Fatalf("the section's release transaction = %+v, want the released claim", c)
		}
		h.wantState(StateSuspended)
		h.wantCalls("Resume", 0)

		h.clock.Advance(0)
		h.settle(h.m)
		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
	})

	t.Run("a launch replaces the owed release for good even at the same generation", func(t *testing.T) {
		tx := &releaseTransaction{}
		var store parkWriteFails
		h := pacedHarness(t, wakeRate, func(d *Deps) {
			d.ReleaseWithoutWorkReady = func(context.Context) (bool, string) { return true, "ok" }
			d.ReleaseWithoutWorkTx = tx.ReleaseWithoutWorkTx
			store = parkWriteFails{memStore: d.Store.(*memStore), token: testToken, failing: &atomic.Bool{}}
			d.Store = store
		})
		tx.store = h.store
		h.reach(StateReady)
		loc := h.locator()
		// The store takes no release transaction from here, nor the write of this claim as
		// launching.
		tx.failNext(100, brokenConnection())
		store.failing.Store(true)
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}); err == nil {
			t.Fatal("the release whose transaction the store did not take answered no error")
		}
		generation := h.claim().Generation
		// Spend the burst, so the message's wake waits in the pacing with no launch made yet.
		other := h.machineFor(wakeClaim(secondToken, StateQueued))
		h.mustPostTo(other, RequestSpawn{Claim: secondToken})

		// The message wakes the released claim: its admission lands, and its launch goes ahead to
		// wait in the pacing, whose write as launching the store does not take.
		if err := h.handle(MessageMarked{Claim: h.token, At: h.clock.Now().Add(time.Second)}); err != nil {
			t.Fatalf("the message reaching the released claim = %v", err)
		}
		h.wantState(StateLaunching)
		h.wantCalls("Resume", 0)
		if got := h.claim().Generation; got != generation {
			t.Fatalf("the waiting launch's generation = %d, want %d: it has made no launch", got, generation)
		}
		tx.want(t, false, false)

		// The idle release suspends the waiting launch back to released, at the same generation:
		// its write is the plain one, and the replaced release's transaction is never made.
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased, Reason: "the idle release of the claim's pod"})

		if c := h.claim(); !c.Released() || c.Generation != generation {
			t.Fatalf("the claim after the idle release = %s by %s at generation %d, want it released at %d", c.State, c.SuspendedBy, c.Generation, generation)
		}
		if row := h.store.load(h.token); !row.Released() {
			t.Fatalf("the row after the idle release = %s by %s, want it released", row.State, row.SuspendedBy)
		}
		if owed := h.owedNow(); owed != nil {
			t.Fatalf("the machine still owes %+v after the idle release's write landed", owed)
		}
		tx.want(t, false, false)

		h.clock.Advance(testProbe)
		h.settle(h.m)
		tx.want(t, false, false)
	})

	t.Run("a failed wake of the mark the release found is tried again at the probe interval", func(t *testing.T) {
		tx := &releaseTransaction{}
		var asked atomic.Int32
		h := newReleaseHarness(t, queuedClaim(), func(d *Deps) {
			d.ReleaseWithoutWorkTx = tx.ReleaseWithoutWorkTx
			// The daemon's read of whether the message may wake the claim fails once.
			d.MayWakeReleasedMessage = func(context.Context, Claim) (bool, error) {
				if asked.Add(1) == 1 {
					return false, brokenConnection()
				}
				return true, nil
			}
		})
		tx.store = h.store
		h.reach(StateReady)
		// A listener's report marked the claim's row before the release locked it, so the mark
		// the release's transaction finds is the message's only record.
		tx.answerMark(h.clock.Now().Add(time.Second))

		h.observeDisplaced(runtime.Gone)

		tx.want(t, true)
		if c := h.claim(); !c.Released() || !c.MessageMarked() {
			t.Fatalf("the claim after the failed wake = %s by %s marked %v, want it released with its mark standing", c.State, c.SuspendedBy, c.MessageMarked())
		}
		h.wantCalls("Resume", 0)
		if got := h.records.of(releasedWakeFailedLine); len(got) != 1 {
			t.Fatalf("%q logged %d times, want 1", releasedWakeFailedLine, len(got))
		}

		// Time alone brings the wake again, and the read answers now.
		h.clock.Advance(testProbe)
		h.settle(h.m)
		h.wantState(StateLaunching)
		h.wantCalls("Resume", 1)
		if got := asked.Load(); got != 2 {
			t.Fatalf("the daemon was asked whether the message may wake the claim %d times, want 2", got)
		}
	})
}

// A release of a claim with no work that follows a loss writes the loss's work advance through the
// release's own transaction, and once that transaction lands the machine owes the advance no more:
// the release confirms what it wrote, as every claim write that lands does.
func TestAReleaseWithoutWorkConfirmsTheWorkAdvanceItsTransactionWrote(t *testing.T) {
	tx := &releaseTransaction{}
	h := newReleaseHarness(t, queuedClaim(), func(d *Deps) { d.ReleaseWithoutWorkTx = tx.ReleaseWithoutWorkTx })
	tx.store = h.store
	h.reach(StateIdle)
	// Background work runs, so the pod's end may have lost it.
	h.reportActivity("subagent")
	before := h.store.load(h.token).WorkRevision

	h.observeDisplaced(runtime.Gone)

	released := tx.want(t, true)[0].claim
	if !released.Released() || len(released.WorkAdvance.IDs) == 0 {
		t.Fatalf("the release transaction = %s by %s with work advance %+v, want the released claim carrying the loss", released.State, released.SuspendedBy, released.WorkAdvance)
	}
	op := released.WorkAdvance.IDs[len(released.WorkAdvance.IDs)-1]
	if row := h.store.load(h.token); row.WorkRevision <= before || row.WorkRevisionOp != op {
		t.Fatalf("the row after the release has work revision %d by %q, want past %d by %q", row.WorkRevision, row.WorkRevisionOp, before, op)
	}
	h.m.mu.Lock()
	owed, confirmed := h.m.workAdvance, h.m.claim.WorkRevisionOp
	h.m.mu.Unlock()
	if len(owed.IDs) != 0 || confirmed != op {
		t.Fatalf("the machine owes work advance %+v and holds %q confirmed after the release landed, want none owed and %q confirmed", owed, confirmed, op)
	}
}
