package supervise

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type takeHoldCase struct {
	name, hold string
	arrange    func(*testing.T) (*takeHarness, func())
}

func takeHoldCases() []takeHoldCase {
	return []takeHoldCase{
		{"paused", HoldProjectPaused, func(t *testing.T) (*takeHarness, func()) {
			paused := false
			h := readyForHold(t, queuedClaim(), func(d *Deps) { d.Paused = func() (int64, bool) { return 7, paused } })
			queueForHold(h, "")
			paused = true
			return h, func() { paused = false; h.must(ResumePause{Claim: h.token, Pause: 7}) }
		}},
		{"not ready", HoldNotReady, func(t *testing.T) (*takeHarness, func()) {
			h := newTakeHarness(t)
			h.manualTakes()
			h.reach(StateRegistered)
			queueForHold(h, "")
			return h, h.ready
		}},
		{"own turn", HoldInTurn, func(t *testing.T) (*takeHarness, func()) {
			h := readyForHold(t, queuedClaim())
			h.must(StreamTurnStart{Claim: h.token})
			queueForHold(h, "")
			return h, func() { h.must(StreamTurnEnd{Claim: h.token}) }
		}},
		{"suspension", HoldSuspension, func(t *testing.T) (*takeHarness, func()) {
			h := workingTakeClaim(t)
			if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); !suspensionHeld(err) {
				t.Fatalf("suspend mid-turn = %v, want held", err)
			}
			h.rt.FailSuspend(errBoom)
			_ = h.handle(StreamTurnEnd{Claim: h.token}) // The refusal leaves the suspension held.
			h.manualTakes()
			queueForHold(h, "")
			return h, func() {
				// Clear only the suspension record to isolate its gate from the next launch's ready.
				h.m.mu.Lock()
				h.m.dropHeld()
				h.m.mu.Unlock()
				wakeHeldTake(h)
			}
		}},
		{"launch waits", HoldLaunchWaits, func(t *testing.T) (*takeHarness, func()) {
			h := readyForHold(t, queuedClaim(), pacedDeps(wakeRate))
			queueForHold(h, "")
			h.observe(runtime.StaleAddress)
			waiting := h.wantWaitingWake(WakeLaunch)
			return h, func() { h.advance(waiting.At.Sub(h.clock.Now())); h.relaunched() }
		}},
		{"process gone", HoldProcessGone, func(t *testing.T) (*takeHarness, func()) {
			h := readyForHold(t, queuedClaim())
			queueForHold(h, "")
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.m.deps.Store = store
			gone := RuntimeObservation{Observation: runtime.Observation{
				Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs,
			}}
			if err := h.handle(gone); err == nil {
				t.Fatal("the lifecycle check did not refuse the relaunch")
			}
			h.wantState(StateReady)
			if !h.claim().ProcessGone || h.m.launchWaits() {
				t.Fatal("want a gone process still recorded with no replacement waiting")
			}
			return h, func() {
				store.failing = false
				h.must(gone)
				h.relaunched()
			}
		}},
		{"update round", HoldUpdateRound, func(t *testing.T) (*takeHarness, func()) {
			h := updateTakeHarness(t, PodUpdateContract)
			h.manualTakes()
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			h.must(StreamTurnStart{Claim: h.token})
			h.signalUpdate("c0ffee")
			h.must(StreamTurnEnd{Claim: h.token})
			queueForHold(h, "")
			return h, func() { h.must(PodUpdateEnded{Claim: h.token, Round: testRound}) }
		}},
		{"stale plugin", HoldStalePlugin, func(t *testing.T) (*takeHarness, func()) {
			h := readyForHold(t, queuedClaim())
			queueForHold(h, "")
			h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = testTakeContract+1, true
			return h, func() { h.m.deps.PluginContract = testTakeContract; wakeHeldTake(h) }
		}},
		{"provider error", HoldProviderError, func(t *testing.T) (*takeHarness, func()) {
			h := workingTakeClaim(t)
			h.manualTakes()
			h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})
			return h, func() { h.advance(promptRetryFirst) }
		}},
		{"session not held", HoldSessionNotHeld, func(t *testing.T) (*takeHarness, func()) {
			h := readyForHold(t, queuedClaim())
			queueForHold(h, "")
			h.store.setHold(sessionID(session), testerToken)
			h.restart()
			return h, func() { h.store.setHold(sessionID(session), h.token); wakeHeldTake(h) }
		}},
		{"root hears", HoldRootHears, func(t *testing.T) (*takeHarness, func()) {
			hears := false
			h := readyForHold(t, rootClaim(), func(d *Deps) {
				d.RootHears = func(context.Context, Claim, Delivery) (bool, error) { return hears, nil }
			})
			queueForHold(h, "")
			return h, func() { hears = true; wakeHeldTake(h) }
		}},
		{"issue in turn", HoldIssueInTurn, func(t *testing.T) (*takeHarness, func()) {
			inTurn := true
			h := readyForHold(t, queuedClaim(), func(d *Deps) {
				d.Identity = adoptingIdentity
				d.IssueInTurn = func(string, claim.Token) (claim.Token, bool) { return testerToken, inTurn }
			})
			queueForHold(h, phase.Implementing)
			return h, func() { inTurn = false; wakeHeldTake(h) }
		}},
		{"merge forward owed", HoldInTurn, func(t *testing.T) (*takeHarness, func()) {
			record := &mergeForwardRecord{}
			record.asks()
			h := mergeForwardHarness(t, testerClaim(), record)
			testersTask(h)
			return h, func() { record.ends(); wakeHeldTake(h) }
		}},
		{"delivery waits", "delivery-waits", func(t *testing.T) (*takeHarness, func()) {
			var wait error = errBoom
			h := readyForHold(t, testerClaim(), func(d *Deps) { d.DeliveryWaits = func(Claim) error { return wait } })
			queueForHold(h, "")
			return h, func() { wait = nil; wakeHeldTake(h) }
		}},
		{"review head moved", "review-head", func(t *testing.T) (*takeHarness, func()) {
			head := "old"
			c := queuedClaim()
			c.Role = claim.RoleReviewer
			h := newTakeHarnessOf(t, c, func(d *Deps) { d.ReviewHead = func(context.Context, string) (string, error) { return head, nil } })
			h.specs.setReviewHead(head)
			h.manualTakes()
			h.reach(StateReady)
			queueForHold(h, "")
			head = "new"
			h.specs.setReviewHead(head)
			return h, func() { h.relaunched() }
		}},
		{"review head unanswered", "review-head", func(t *testing.T) (*takeHarness, func()) {
			var readErr error = errBoom
			c := queuedClaim()
			c.Role = claim.RoleReviewer
			h := readyForHold(t, c, func(d *Deps) { d.ReviewHead = func(context.Context, string) (string, error) { return "", readErr } })
			queueForHold(h, "")
			return h, func() { readErr = nil; wakeHeldTake(h) }
		}},
		{"adoption background work", "adoption-background", func(t *testing.T) (*takeHarness, func()) {
			hold := AdoptionBackgroundHold{Holder: testerToken, Kinds: []string{"subagent"}, Since: epoch}
			h := readyForHold(t, queuedClaim(), func(d *Deps) {
				d.Identity = adoptingIdentity
				d.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) { return hold, nil }
			})
			queueForHold(h, phase.Implementing)
			return h, func() { hold = AdoptionBackgroundHold{}; wakeHeldTake(h) }
		}},
		{"adoption awaiting activity report", "adoption-background", func(t *testing.T) (*takeHarness, func()) {
			const grace = time.Second
			hold := AdoptionBackgroundHold{Holder: testerToken, AwaitingReport: true, RetryAt: epoch.Add(grace)}
			h := readyForHold(t, queuedClaim(), func(d *Deps) {
				d.Identity = adoptingIdentity
				d.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) { return hold, nil }
			})
			queueForHold(h, phase.Implementing)
			return h, func() { hold = AdoptionBackgroundHold{}; h.advance(grace) }
		}},
		{"start owed, adoption background work", HoldAdoptionBackground, func(t *testing.T) (*takeHarness, func()) {
			// No GitHub Apps, so the task adopts nothing (adopts); its start at the branch still
			// moves the working copy, so the issue's background work holds it as it holds an
			// adoption (takeAdoptionHold).
			hold := AdoptionBackgroundHold{Holder: testerToken, Kinds: []string{"subagent"}, Since: epoch}
			h := readyForHold(t, queuedClaim(), func(d *Deps) {
				d.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) { return hold, nil }
			})
			h.rt.ScriptStartAtBranch(movedTo)
			h.must(RequestDeliver{Claim: h.token, Task: "the pending task", Phase: phase.Implementing, Generation: 7, StartAt: nextChangeAt})
			return h, func() { hold = AdoptionBackgroundHold{}; wakeHeldTake(h) }
		}},
		{"adoption unseen turn", HoldInTurn, func(t *testing.T) (*takeHarness, func()) {
			h := readyForHold(t, queuedClaim(), func(d *Deps) { d.Identity = adoptingIdentity })
			queueForHold(h, phase.Implementing)
			h.conn.SetStreaming(true)
			return h, func() { h.conn.SetStreaming(false); h.must(StreamTurnEnd{Claim: h.token}) }
		}},
		{"look unanswered", "look", func(t *testing.T) (*takeHarness, func()) {
			var readErr error = errBoom
			h := readyForHold(t, queuedClaim(), func(d *Deps) {
				d.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) { return readErr == nil, readErr }
			})
			h.must(RequestDeliver{Claim: h.token, Task: "check production", CheckLook: CheckLook{Look: 1, OpenedAt: epoch}, LookID: "look"})
			return h, func() { readErr = nil; wakeHeldTake(h) }
		}},
		{"adoption refused", HoldAdoption, func(t *testing.T) (*takeHarness, func()) {
			var mintErr error = errBoom
			h := readyForHold(t, queuedClaim(), func(d *Deps) {
				d.Identity = func(ctx context.Context, role claim.Role, issue string) (runtime.GitIdentity, error) {
					if mintErr != nil {
						return runtime.GitIdentity{}, mintErr
					}
					return adoptingIdentity(ctx, role, issue)
				}
			})
			queueForHold(h, phase.Implementing)
			return h, func() { mintErr = nil; h.observe(runtime.Alive) }
		}},
	}
}

func readyForHold(t *testing.T, c Claim, set ...func(*Deps)) *takeHarness {
	t.Helper()
	h := newTakeHarnessOf(t, c, set...)
	h.manualTakes()
	h.reach(StateReady)
	return h
}

func queueForHold(h *takeHarness, p phase.Phase) {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: "the pending task", Phase: p, Generation: 7})
}

func wakeHeldTake(h *takeHarness) {
	h.t.Helper()
	h.must(IssueTurnEnded{Claim: h.token})
}

func wantHeldTake(t *testing.T, h *takeHarness, hold string) TaskValue {
	t.Helper()
	value := h.seen()
	adoptions := len(h.calls("AdoptWorkingCopy"))
	answer, err := h.takeValue(value)
	if err != nil || answer.Outcome != TakeOutcomeRefused || answer.Hold != hold {
		t.Fatalf("take = %+v, %v; want refused by %q", answer, err, hold)
	}
	h.wantCalls("AdoptWorkingCopy", adoptions)
	if p := h.pending(); p.Number != value.Number || p.taken() {
		t.Fatalf("pending = %+v; want task %d untaken", p, value.Number)
	}
	if c := h.store.load(h.token); c.TaskSeenRevision != value.revision() || c.TaskTakeState != TakeRefused {
		t.Fatalf("stored seen = %+v, take = %q; want a refusal at %+v", c.TaskSeenRevision, c.TaskTakeState, value.revision())
	}
	if got, ok := h.taskValues().value(h.token); !ok || got != value {
		t.Fatalf("value = %+v, %t; want the refused revision %+v kept", got, ok, value)
	}
	return value
}

func TestTakeIsRefusedByEachHoldOfTodaysSend(t *testing.T) {
	for _, tc := range takeHoldCases() {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := tc.arrange(t)
			wantHeldTake(t, h, tc.hold)
		})
	}
}

func TestTheValueIsWrittenAgainAtTheEndOfEachHold(t *testing.T) {
	for _, tc := range takeHoldCases() {
		t.Run(tc.name, func(t *testing.T) {
			h, release := tc.arrange(t)
			before := wantHeldTake(t, h, tc.hold)
			writes := len(h.taskValues().written())
			release()
			wantWrittenAgain(t, h, h.token, before)
			if got := len(h.taskValues().written()) - writes; got != 1 {
				t.Fatalf("writes after the hold ended = %d; want one", got)
			}
			h.mustTake()
		})
	}
	t.Run("first write", func(t *testing.T) {
		h := readyForHold(t, queuedClaim())
		queueForHold(h, "")
		if writes := h.taskValues().written(); len(writes) != 1 || writes[0].Number != h.pending().Number {
			t.Fatalf("first bucket writes = %+v; want one for the task", writes)
		}
	})
	t.Run("taken back and owed again", func(t *testing.T) {
		h := workingTakeClaim(t)
		h.manualTakes()
		before := h.seen()
		h.errorTurn(ProviderError{Status: 529})
		h.advance(promptRetryFirst)
		wantWrittenAgain(t, h, h.token, before)
		h.mustTake()
	})
}

func TestTakeIsDroppedByEachDropOfTodaysSend(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Deps, *Delivery)
	}{
		{"update ask of a round left", func(_ *Deps, p *Delivery) { p.ID = updateTaskID(testRound) }},
		{"spent relaunch", func(_ *Deps, p *Delivery) { p.ID = relaunchTaskID() }},
		{"phase left", func(d *Deps, p *Delivery) {
			p.Phase = phase.Implementing
			d.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
		}},
		{"look ended", func(d *Deps, p *Delivery) {
			p.CheckLook, p.LookID = CheckLook{Look: 1, OpenedAt: epoch}, "look"
			d.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) { return false, nil }
		}},
		{"retro wake no longer owed", func(d *Deps, p *Delivery) {
			p.ID = RetroWakeTaskID("old")
			d.RetroWakeHolds = func(context.Context, string) (bool, error) { return false, nil }
		}},
		{"retro closed", func(d *Deps, p *Delivery) {
			p.RetroRun = 7
			d.RetroAfterCloseHolds = func(context.Context, string, RetroRun) (bool, error) { return false, nil }
		}},
		{"news only no longer has text", func(d *Deps, p *Delivery) {
			p.Phase, p.News, p.NewsOnly = phase.Implementing, []byte("old news"), true
			d.TaskText = func(context.Context, Claim, Delivery) (string, []byte, error) { return "", []byte("current news"), nil }
			d.DesignNews = func(_ context.Context, _ Claim, p Delivery) (string, []byte, error) { return p.Task, p.News, nil }
		}},
		{"root task narrows to nothing", func(d *Deps, p *Delivery) {
			p.Resume = []byte("saved wait")
			d.RootTask = func(context.Context, Claim, Delivery) (string, []byte, []byte, error) { return "", nil, nil, nil }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixture(StateReady)
			c.PluginContract, c.TaskWritten = testTakeContract, 1
			c.Pending.Number, c.Pending.Generation = 1, 7
			h := newBareTakeHarness(t)
			tc.change(&h.deps, c.Pending)
			h.restore(c)
			h.conns.Register(h.token, h.conn)
			h.manualTakes()
			if answer := h.take(); answer.Outcome != TakeOutcomeDropped {
				t.Fatalf("take = %+v; want dropped", answer)
			}
			if p := h.claim().Pending; p != nil {
				t.Fatalf("pending = %+v after drop; want nil", p)
			}
			if p, held := h.store.delivery(h.token); held {
				t.Fatalf("store still holds dropped delivery %+v", p)
			}
			if _, held := h.taskValues().value(h.token); held {
				t.Fatal("bucket still holds the dropped task's value")
			}
			if deletes := h.taskValues().deleted(); len(deletes) != 1 || deletes[0] != h.token {
				t.Fatalf("deletes = %v; want one for %s", deletes, h.token)
			}
		})
	}
}

func TestTakeReadsCurrentNumberedTaskText(t *testing.T) {
	h := readyForHold(t, queuedClaim(), func(d *Deps) {
		d.TaskText = func(context.Context, Claim, Delivery) (string, []byte, error) {
			return "current instructions", nil, nil
		}
	})
	queueForHold(h, phase.Implementing)
	before := h.pending()
	if got := h.mustTake(); got != "current instructions" {
		t.Fatalf("take text = %q; want current instructions", got)
	}
	if p, _ := h.store.delivery(h.token); p.ID != before.ID || p.Number != before.Number || p.Task != "current instructions" {
		t.Fatalf("stored delivery = %+v; want the same ID and number with the current text", p)
	}
}
