package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type clearRig struct {
	*harness
	old     string
	holder  notify.Holder
	unread  error
	asked   int
	refused []WriteRefusal
}

const clearTaker = claim.Token("legion-legion-LEGION-943-implementer")

func newClearRig(t *testing.T, epoch uint64) *clearRig {
	t.Helper()
	r := &clearRig{harness: newHarnessOf(t, controllerClaim()),
		holder: notify.Holder{Session: "ses_other", State: notify.StateLive, Epoch: epoch, Side: notify.Listener}}
	r.old = agedSession(r.clock.Now(), time.Hour)
	r.upOn(r.old)
	r.must(StreamTurnStart{Claim: r.token})
	r.must(StreamTurnEnd{Claim: r.token})
	r.deps.RoleHolder = func(context.Context, string) (notify.Holder, error) {
		r.asked++
		return r.holder, r.unread
	}
	r.deps.ClaimWriteRefused = func(w WriteRefusal) { r.refused = append(r.refused, w) }
	r.store.setHold(sessionID(r.old), clearTaker)
	r.restart()
	return r
}

func (r *clearRig) age() {
	r.t.Helper()
	r.withSessionAge(time.Minute)
}

func (r *clearRig) wantKept(when string) {
	r.t.Helper()
	if memory, stored := r.claim(), r.store.load(r.token); memory.Session != r.old || stored.Session != r.old {
		r.t.Fatalf("%s the claim records session %q in memory and %q in the store, want %s kept in both", when, memory.Session, stored.Session, r.old)
	}
	if len(r.refused) != 0 {
		r.t.Fatalf("%s the refused clear was reported as a refused write %d times, want never: it is no defect", when, len(r.refused))
	}
}

func (r *clearRig) wantKeptThrough(spawns int) {
	r.t.Helper()
	r.wantKept("after the refused clear")
	if err := r.m.TakeReadmission(r.ctx, Readmission{Issue: "LEGION-208", Seq: 1}); err != nil {
		r.t.Fatalf("one more write of the claim = %v", err)
	}
	r.wantKept("after one more write of the claim")
	r.withSessionAge(0)
	r.store.setHold(sessionID(r.old), r.token)
	resumes := len(r.calls("Resume"))
	switch c := r.claim(); {
	case c.Locator != nil:
		r.dies()
	case IsGone(c.State):
		r.must(RequestRetry{Claim: r.token})
	default:
		r.must(RequestSpawn{Claim: r.token, Exempt: true})
	}
	r.wantKept("after the next launch")
	if got := len(r.calls("Resume")); got != resumes+1 {
		r.t.Fatalf("the next launch asked the runtime for %d resumes, want one of %s", got-resumes, r.old)
	}
	r.restart()
	r.wantKept("after a restart")
	if got := len(r.calls("Spawn")); got != spawns {
		r.t.Fatalf("the runtime was asked for %d fresh spawns after the refused clear, want none", got-spawns)
	}
}

func (r *clearRig) gone() error {
	return r.handle(RuntimeObservation{Observation: runtime.Observation{Locator: r.locator(), Kind: runtime.Gone, At: r.clock.Now()}})
}

func (r *clearRig) wantSuperseded(epoch, highest uint64) {
	r.t.Helper()
	lines := r.records.of(supersededLine)
	if len(lines) != 1 {
		r.t.Fatalf("the refused clear wrote %d superseded lines, want one", len(lines))
	}
	for name, want := range map[string]any{"role": string(r.token), "epoch": epoch, "highestEpoch": highest} {
		if got, ok := lines[0].attr(name); !ok || got.Any() != want {
			r.t.Fatalf("the superseded line gives %s %v, want %v", name, got, want)
		}
	}
}

func TestARefusedClearClearsNothing(t *testing.T) {
	t.Parallel()
	raisedAfterTheRead := func(r *clearRig, epoch uint64) {
		r.store.epochRead = func() { r.store.epochs[string(r.token)], r.store.epochRead = epoch, nil }
	}

	t.Run("the replacement of an old session, on an answer below the epoch seen", func(t *testing.T) {
		r := newClearRig(t, 5)
		r.age()
		r.store.seenEpoch(string(r.token), 6)
		_, spawns := r.startsSoFar()
		_ = r.gone()
		r.wantSuperseded(5, 6)
		r.wantKeptThrough(spawns)
	})

	t.Run("the replacement of an old session, a newer holder seen between the question and the write", func(t *testing.T) {
		r := newClearRig(t, 5)
		r.age()
		raisedAfterTheRead(r, 6)
		_, spawns := r.startsSoFar()
		err := r.gone()
		if !errors.Is(err, ErrForgetWaitsForRole) {
			t.Fatalf("the launch whose clear was refused at the write = %v, want a refusal that waits for the role", err)
		}
		r.wantSuperseded(5, 6)
		r.wantKeptThrough(spawns)
	})

	t.Run("a fresh session somebody asked for, on an answer below the epoch seen", func(t *testing.T) {
		r := newClearRig(t, 5)
		r.store.seenEpoch(string(r.token), 6)
		locator, stops := r.locator(), len(r.calls("Stop"))
		err := r.handle(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		var refused *RefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrForgetWaitsForRole) {
			t.Fatalf("the fresh session = %v, want the refusal of a clear that waits for the role", err)
		}
		if got := r.locator(); got.Incarnation != locator.Incarnation || len(r.calls("Stop")) != stops {
			t.Fatalf("the refused fresh session ended the process %s, want it left alone", locator.Incarnation)
		}
		r.wantSuperseded(5, 6)
		r.wantKeptThrough(len(r.calls("Spawn")))
	})

	t.Run("a fresh session somebody asked for, a newer holder seen between the question and the write", func(t *testing.T) {
		r := newClearRig(t, 5)
		r.must(RequestEnd{Claim: r.token})
		r.store.epochRead = func() {
			r.store.epochRead = func() { r.store.epochs[string(r.token)], r.store.epochRead = 6, nil }
		}
		err := r.handle(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		var refused *RefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrForgetWaitsForRole) || !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the fresh session = %v, want the refusal of a clear that waits for the role", err)
		}
		r.wantSuperseded(5, 6)
		r.wantKeptThrough(len(r.calls("Spawn")))
	})

	t.Run("a fresh session of an agent that runs, a newer holder seen between the question and the write", func(t *testing.T) {
		r := newClearRig(t, 5)
		r.store.epochRead = func() {
			r.store.epochRead = func() { r.store.epochs[string(r.token)], r.store.epochRead = 6, nil }
		}
		err := r.handle(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		var refused *RefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrForgetWaitsForRole) {
			t.Fatalf("the fresh session = %v, want the refusal of a clear that waits for the role", err)
		}
		if c := r.claim(); c.State != StateQueued || c.Locator != nil {
			t.Fatalf("UNKNOWN: the refused fresh session left the claim %s with the process %+v, so its agent was not ended before the clear", c.State, c.Locator)
		}
		r.wantSuperseded(5, 6)
		r.wantKeptThrough(len(r.calls("Spawn")))
	})

	t.Run("a retry in a new session, on an answer below the epoch seen", func(t *testing.T) {
		r := newClearRig(t, 5)
		r.must(RequestEnd{Claim: r.token})
		r.store.seenEpoch(string(r.token), 6)
		forgot, err := r.m.PrepareAskedRetry(r.ctx, AskedByOperator, true)
		var refused *RefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrForgetWaitsForRole) || forgot != "" {
			t.Fatalf("the preparation of the retry left %q behind (%v), want the refusal of a clear that waits for the role", forgot, err)
		}
		r.wantSuperseded(5, 6)
		r.wantKeptThrough(len(r.calls("Spawn")))
	})

	t.Run("a retry in a new session, a newer holder seen between the question and the write", func(t *testing.T) {
		r := newClearRig(t, 5)
		r.must(RequestEnd{Claim: r.token})
		raisedAfterTheRead(r, 6)
		forgot, err := r.m.PrepareAskedRetry(r.ctx, AskedByOperator, true)
		var refused *RefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrForgetWaitsForRole) || forgot != "" {
			t.Fatalf("the preparation of the retry left %q behind (%v), want the refusal of a clear that waits for the role", forgot, err)
		}
		r.wantSuperseded(5, 6)
		r.wantKeptThrough(len(r.calls("Spawn")))
	})

	t.Run("a retry in a new session raises the epoch", func(t *testing.T) {
		r := newClearRig(t, 7)
		r.must(RequestEnd{Claim: r.token})
		forgot, err := r.m.PrepareAskedRetry(r.ctx, AskedByOperator, true)
		if err != nil || forgot != r.old {
			t.Fatalf("the preparation of the retry left %q behind (%v), want %s", forgot, err, r.old)
		}
		if memory, stored := r.claim(), r.store.load(r.token); memory.Session != "" || stored.Session != "" || stored.Abandoned.Session != r.old {
			t.Fatalf("the claim records %q in memory and %q in the store, abandoned %q; want %s left behind", memory.Session, stored.Session, stored.Abandoned.Session, r.old)
		}
		if got := r.store.epochs[string(r.token)]; got != 7 {
			t.Fatalf("the epoch seen for the role is %d after the clear, want 7", got)
		}
	})

	t.Run("a clear raises the epoch, and its number does not stay on the claim", func(t *testing.T) {
		r := newClearRig(t, 7)
		r.must(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		if stored := r.store.load(r.token); stored.Session != "" || stored.Abandoned.Session != r.old {
			t.Fatalf("the claim records %q and abandoned %q, want %s left behind", stored.Session, stored.Abandoned.Session, r.old)
		}
		role := string(r.token)
		if got := r.store.epochs[role]; got != 7 {
			t.Fatalf("the epoch seen for the role is %d after the clear, want 7", got)
		}
		r.store.seenEpoch(role, 8)
		r.connect()
		r.register()
		r.ready()
		if stored := r.store.load(r.token); stored.Session != session || stored.State != StateReady {
			t.Fatalf("after a newer holder the claim's next writes left it %s on %q, want ready on %s", stored.State, stored.Session, session)
		}
		if got := r.store.epochs[role]; got != 8 {
			t.Fatalf("a later write of the claim moved the epoch to %d, want 8", got)
		}
	})

	t.Run("a clear that the store took, whose answer was lost, is not undone by the write that repairs it", func(t *testing.T) {
		r := newClearRig(t, 7)
		r.age()
		r.store.lostAnswer = dialFailure(t)
		if err := r.gone(); err == nil {
			t.Fatal("the launch's write was answered, want its answer lost")
		}
		if stored := r.store.load(r.token); stored.Session != "" {
			t.Fatalf("the store has not taken the clear: the claim records %q", stored.Session)
		}
		r.store.lostAnswer = nil
		var repaired []Claim
		r.store.onPut = func(c Claim) { repaired = append(repaired, c) }
		r.holder.Epoch, r.unread = 0, errors.New("no answer says who holds the role")
		if err := r.m.TakeReadmission(r.ctx, Readmission{Issue: "LEGION-208", Seq: 1}); err != nil {
			t.Fatal(err)
		}
		if len(repaired) == 0 || repaired[0].Session != "" || repaired[0].ClearedAtEpoch != 7 {
			t.Fatalf("the repair wrote %+v, want the clear with epoch 7 first", repaired)
		}
		r.advance(testProbe)
		if memory, stored := r.claim(), r.store.load(r.token); memory.Session == r.old || stored.Session == r.old || stored.Abandoned.Session != r.old {
			t.Fatalf("the claim records %q in memory and %q in the store, abandoned %q; want %s left behind", memory.Session, stored.Session, stored.Abandoned.Session, r.old)
		}
		if lines := r.records.of(sessionAgedOutLine); len(lines) != 1 {
			t.Fatalf("the log says %d times that a fresh session starts, want once", len(lines))
		}
	})

	t.Run("a write of the clear that the store did not take is made again with the same number", func(t *testing.T) {
		r := newClearRig(t, 7)
		r.age()
		r.store.fail("PutClaim", dialFailure(t))
		if err := r.gone(); err == nil {
			t.Fatal("the launch's write landed, want it to fail")
		}
		r.wantKept("while the store has not taken the clear")
		if err := r.m.HoldsItsSession(r.ctx); err == nil {
			t.Fatal("the claim says that it holds its session, though its row still names one that another claim holds")
		}
		if lines := r.records.of(sessionAgedOutLine); len(lines) != 0 {
			t.Fatalf("the log says %d times that a fresh session starts, though the store has not taken the clear", len(lines))
		}
		r.store.fail("PutClaim", nil)
		r.store.seenEpoch(string(r.token), 7)
		r.advance(testProbe)
		if stored := r.store.load(r.token); stored.Session != "" || stored.Abandoned.Session != r.old {
			t.Fatalf("the claim records %q and abandoned %q after the repeated write, want %s left behind", stored.Session, stored.Abandoned.Session, r.old)
		}
		if lines := r.records.of(sessionAgedOutLine); len(lines) != 1 {
			t.Fatalf("the log says %d times that a fresh session starts, want once", len(lines))
		}
	})

	t.Run("a release of the names while the clear waits, once a newer holder was seen", func(t *testing.T) {
		r := newClearRig(t, 7)
		r.age()
		r.store.fail("PutClaim", dialFailure(t))
		if err := r.gone(); err == nil {
			t.Fatal("UNKNOWN: the launch's write landed, so no clear waits")
		}
		r.store.fail("PutClaim", nil)
		r.store.seenEpoch(string(r.token), 8)
		_, err := r.m.ReleaseNames(r.ctx)
		var refused *RefusedError
		if !errors.As(err, &refused) || refused.Request != "release-names" || !errors.Is(err, ErrForgetWaitsForRole) {
			t.Fatalf("the release = %v, want the refusal of a release-names that waits for the role", err)
		}
		r.wantSuperseded(7, 8)
		r.wantKept("after the refused release")
	})

	t.Run("a task that is retired while the clear waits leaves no number on the claim", func(t *testing.T) {
		r := newClearRig(t, 7)
		r.must(RequestDeliver{Claim: r.token, Task: "read the board"})
		r.age()
		r.store.fail("PutClaim", dialFailure(t))
		if err := r.gone(); err == nil {
			t.Fatal("UNKNOWN: the launch's write landed, so no clear waits")
		}
		r.store.fail("PutClaim", nil)
		r.m.mu.Lock()
		waits, err := r.m.leaving != nil && r.m.claim.Pending != nil, r.m.retirePending(r.ctx)
		r.m.mu.Unlock()
		if err != nil || !waits {
			t.Fatalf("UNKNOWN: a clear and a task waited: %t, and the retirement = %v", waits, err)
		}
		if stored := r.store.load(r.token); stored.Session != "" || stored.Pending != nil {
			t.Fatalf("UNKNOWN: the retirement left the claim on %q with %+v, want the clear made with it", stored.Session, stored.Pending)
		}
		r.store.seenEpoch(string(r.token), 8)
		if err := r.m.TakeReadmission(r.ctx, Readmission{Issue: "LEGION-208", Seq: 1}); err != nil {
			t.Fatalf("a later write of the claim, once a newer holder was seen, = %v; want it made", err)
		}
	})

	t.Run("the replacement of an old session raises the epoch, and its number does not stay on the claim", func(t *testing.T) {
		r := newClearRig(t, 7)
		r.age()
		_ = r.gone()
		role := string(r.token)
		if stored := r.store.load(r.token); stored.Session != "" || r.store.epochs[role] != 7 {
			t.Fatalf("the claim records %q and the epoch seen is %d, want the clear done at 7", stored.Session, r.store.epochs[role])
		}
		r.store.seenEpoch(role, 8)
		r.connect()
		r.register()
		r.ready()
		if stored := r.store.load(r.token); stored.Session != session || stored.State != StateReady || r.store.epochs[role] != 8 {
			t.Fatalf("after a newer holder the claim is %s on %q with the epoch %d, want ready on %s with 8", stored.State, stored.Session, r.store.epochs[role], session)
		}
	})

	t.Run("the epoch already seen allows the clear", func(t *testing.T) {
		r := newClearRig(t, 7)
		r.store.seenEpoch(string(r.token), 7)
		r.must(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		if stored := r.store.load(r.token); stored.Session != "" {
			t.Fatalf("the claim still records %q, want it cleared", stored.Session)
		}
	})

	t.Run("an answer without a number checks nothing and raises nothing", func(t *testing.T) {
		r := newClearRig(t, 0)
		r.store.seenEpoch(string(r.token), 6)
		r.must(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		if stored := r.store.load(r.token); stored.Session != "" {
			t.Fatalf("the claim still records %q, want it cleared as without epochs", stored.Session)
		}
		if got := r.store.epochs[string(r.token)]; got != 6 {
			t.Fatalf("the epoch seen for the role is %d, want 6 unchanged", got)
		}
	})
}

func TestASessionIsClearedOnlyOnAnAnswer(t *testing.T) {
	t.Parallel()
	const hours = 3 * time.Hour
	answering := func(t *testing.T, holder notify.Holder, unread error) *clearRig {
		r := newClearRig(t, 0)
		r.holder, r.unread = holder, unread
		return r
	}
	own := func(r *clearRig, state string) notify.Holder {
		return notify.Holder{Session: r.old, State: state, Gone: state == "gone", Epoch: 7, Side: notify.RoleService}
	}

	for _, unread := range []error{
		&notify.UndecidedError{Role: "legion-legion-controller", Answer: "unavailable", AfterMS: 1000, Err: errors.New("the role service answered unavailable")},
		&notify.UndecidedError{Role: "legion-legion-controller", Answer: notify.AnswerUnreadable, Err: errors.New("the role service's answer cannot be read")},
		&notify.UndecidedError{Role: "legion-legion-controller", Answer: notify.AnswerNone, Err: errors.Join(notify.ErrNoAnswer)},
		&notify.SetupError{Fault: notify.FaultCaller, Role: "legion-legion-controller", Fix: "the role service answered not_allowed"},
	} {
		t.Run(unread.Error()+" for hours, to a clear somebody asks for", func(t *testing.T) {
			r := answering(t, notify.Holder{}, unread)
			spawns := len(r.calls("Spawn"))
			for range 3 {
				err := r.handle(RequestFreshSession{Claim: r.token, By: AskedByOperator})
				var refused *RefusedError
				if !errors.As(err, &refused) || !errors.Is(err, ErrForgetWaitsForRole) || !strings.Contains(err.Error(), unread.Error()) {
					t.Fatalf("the fresh session = %v, want a refusal that waits and names %q", err, unread)
				}
				r.wantKept("while nobody has said who holds the role")
				r.advance(hours / 3)
			}
			if got := len(r.calls("Spawn")); got != spawns {
				t.Fatalf("%d agents started in the place of the session, want none", got-spawns)
			}
			r.unread = nil
			r.must(RequestFreshSession{Claim: r.token, By: AskedByOperator})
			if stored := r.store.load(r.token); stored.Session != "" || r.asked < 4 {
				t.Fatalf("after an answer the claim records %q, and the holder was asked for %d times; want the clear done and a question at each request", stored.Session, r.asked)
			}
		})

		t.Run(unread.Error()+" to the replacement of an old session", func(t *testing.T) {
			r := answering(t, notify.Holder{}, unread)
			r.age()
			_, spawns := r.startsSoFar()
			_ = r.gone()
			if r.asked == 0 {
				t.Fatal("UNKNOWN: the launch asked nobody, so this case tests nothing")
			}
			r.wantKeptThrough(spawns)
		})
	}

	t.Run("an agent that the daemon stopped keeps its session while its role has no holder", func(t *testing.T) {
		r := answering(t, notify.Holder{}, nil)
		r.must(RequestEnd{Claim: r.token})
		r.advance(hours)
		r.restart()
		r.advance(hours)
		r.wantKept("while the agent is stopped")
		if r.asked != 0 {
			t.Fatalf("the daemon asked %d times who holds the role of a stopped agent, want never", r.asked)
		}
		r.must(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		if stored := r.store.load(r.token); stored.Session != "" {
			t.Fatalf("the clear that somebody asked for left %q, want it cleared: nobody holds the role", stored.Session)
		}
	})

	t.Run("the role was released", func(t *testing.T) {
		r := answering(t, notify.Holder{Epoch: 7, Side: notify.RoleService}, nil)
		r.must(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		if stored := r.store.load(r.token); stored.Session != "" {
			t.Fatalf("the claim still records %q, want it cleared: nobody holds the role", stored.Session)
		}
		if got := r.store.epochs[string(r.token)]; got != 7 {
			t.Fatalf("the epoch seen for the role is %d, want 7 from the released lease", got)
		}
	})

	for _, state := range []string{notify.StateLive, notify.StateUnresponsive} {
		t.Run("the claim's own session holds the role and is "+state, func(t *testing.T) {
			r := answering(t, notify.Holder{}, nil)
			r.holder = own(r, state)
			err := r.handle(RequestFreshSession{Claim: r.token, By: AskedByOperator})
			if !errors.Is(err, ErrForgetWaitsForRole) || !strings.Contains(err.Error(), string(notify.RoleService)) || !strings.Contains(err.Error(), state) {
				t.Fatalf("the fresh session = %v, want a refusal that names %s and the state %s", err, notify.RoleService, state)
			}
			r.wantKept("while the session holds the role")
		})
	}

	t.Run("the claim's own session holds the role and is gone", func(t *testing.T) {
		r := answering(t, notify.Holder{}, nil)
		r.holder = own(r, "gone")
		r.must(RequestFreshSession{Claim: r.token, By: AskedByOperator})
		if stored := r.store.load(r.token); stored.Session != "" {
			t.Fatalf("the claim still records %q, want it cleared", stored.Session)
		}
		if got := r.store.epochs[string(r.token)]; got != 7 {
			t.Fatalf("the epoch seen for the role is %d, want 7 from the answer", got)
		}
	})
}

// TestAReplacedTaskSessionKeepsOnlyTheUnsentMessageThatItsLaunchTakesOver ends the session of a worker that holds a
// message. Another message, or one that an agent was sent, refuses the end.
func TestAReplacedTaskSessionKeepsOnlyTheUnsentMessageThatItsLaunchTakesOver(t *testing.T) {
	t.Parallel()
	const delivery = "9d2b8f0a-3c55-4f0e-8d0b-5b6a1f0c7e21"
	for _, tc := range []struct {
		name     string
		ready    bool
		sent     bool
		expected string
		leaves   bool
	}{
		{name: "a kept session, the launch takes the message over", expected: delivery, leaves: true},
		{name: "a kept session, the launch takes another message over", expected: "another"},
		{name: "a kept session, the launch takes no message over"},
		{name: "a ready worker, the launch takes the message over", ready: true, expected: delivery, leaves: true},
		{name: "a ready worker that was sent the message", ready: true, sent: true, expected: delivery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.upOn(session)
			if !tc.ready {
				h.must(RequestEnd{Claim: h.token, Reason: "its last task ended"})
			}
			held := h.claim()
			held.Pending = &Delivery{ID: delivery, Task: "Build it as the earlier release asked.", QueuedAt: h.clock.Now()}
			if tc.sent {
				held.Pending.ConfirmedAt = h.clock.Now()
			}
			if _, err := h.store.PutClaimAndDelivery(h.ctx, held, *held.Pending); err != nil {
				t.Fatal(err)
			}
			h.restart()
			before, stops := h.claim(), len(h.calls("Stop"))
			if before.Pending == nil || before.Pending.ID != delivery || before.Session != session || (before.Locator != nil) != tc.ready {
				t.Fatalf("setup: the worker is %s with session %q and locator %v, holding %+v", before.State, before.Session, before.Locator, before.Pending)
			}
			expected := before
			expected.Pending = nil
			if tc.expected != "" {
				expected.Pending = &Delivery{ID: tc.expected}
			}
			err := h.m.EndIncompatibleTaskSession(h.ctx, expected, EndsWithIssue, claim.RoleTester, "the task runs as another role")
			after := h.claim()
			if after.Pending == nil || after.Pending.ID != delivery {
				t.Fatalf("the worker holds %+v after the end, want its message %s", after.Pending, delivery)
			}
			if !tc.leaves {
				if err == nil || after.Session != session || after.Role != before.Role || len(h.calls("Stop")) != stops {
					t.Fatalf("the end answered %v, left session %q as role %s and stopped %d processes; want a refusal that changes nothing",
						err, after.Session, after.Role, len(h.calls("Stop"))-stops)
				}
				return
			}
			if err != nil || after.Session != "" || after.Role != claim.RoleTester || after.Abandoned.Session != session {
				t.Fatalf("the end answered %v and left session %q as role %s with session %q abandoned; want the session left and the task's role",
					err, after.Session, after.Role, after.Abandoned.Session)
			}
		})
	}
}

// TestATaskStartsInItsOwnRole starts a task on a worker whose last task ran in another role.
func TestATaskStartsInItsOwnRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		kept   string
		role   claim.Role
		notice bool
	}{
		{name: "a worker with no session", role: claim.RoleTester},
		{name: "a recovery with no session", role: claim.RoleTester, notice: true},
		{name: "a worker that kept the session of its last role", kept: session, role: claim.RoleTester},
		{name: "a worker that kept a session of the task's role", kept: session, role: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			if tc.kept != "" {
				h.upOn(tc.kept)
				h.must(RequestEnd{Claim: h.token, Reason: "its last task ended"})
			}
			before, spawns, resumes := h.claim(), len(h.calls("Spawn")), len(h.calls("Resume"))
			if before.Role != claim.RoleImplementer || before.Session != tc.kept || before.Locator != nil {
				t.Fatalf("setup: the worker runs as role %s with session %q and locator %v", before.Role, before.Session, before.Locator)
			}
			start := func() error { return h.m.StartTaskProcessInRole(h.ctx, tc.role, "", false, EndsWithIssue, nil) }
			if tc.notice {
				start = func() error {
					return h.m.StartTaskProcessWithRecoveryNotice(h.ctx, tc.role, "", false, EndsWithIssue,
						func(Claim) bool { return true }, func(context.Context, string) error { return nil }, nil)
				}
			}
			if err := start(); err != nil {
				t.Fatal(err)
			}
			started := append(h.calls("Spawn")[spawns:], h.calls("Resume")[resumes:]...)
			after, abandoned := h.claim(), ""
			if tc.role != before.Role {
				abandoned = tc.kept
			}
			if built := h.specs.last(t); built.Role != tc.role {
				t.Fatalf("the process was built for a claim of role %s, with that role's prompt and GitHub App; want %s", built.Role, tc.role)
			}
			if len(started) != 1 || started[0].Spec.Role != tc.role || (started[0].Method == "Resume") != (tc.kept != "" && abandoned == "") ||
				after.Role != tc.role || after.Abandoned.Session != abandoned {
				t.Fatalf("the start made %+v and left the claim as role %s with session %q abandoned; want one process of role %s, resumed only in a session of that role",
					started, after.Role, after.Abandoned.Session, tc.role)
			}
		})
	}
}

// TestAWorkerThatChangesItsRoleForgetsWhatItsLastRoleServedAs changes the role of a worker whose last role, a role of
// the plan, ran as a reviewer. Until the next process starts, the claim says nothing of the new role's program.
func TestAWorkerThatChangesItsRoleForgetsWhatItsLastRoleServedAs(t *testing.T) {
	t.Parallel()
	const last, next, lastType = claim.Role("auditor"), claim.Role("scribe"), "review"
	for _, tc := range []struct {
		name   string
		kept   string
		role   claim.Role
		starts bool
	}{
		{name: "the session of its last role is left", kept: session, role: next},
		{name: "the same role leaves its session, and the type recorded with it", kept: session, role: last},
		{name: "a start that fails leaves the session of its last role", kept: session, role: next, starts: true},
		{name: "a start that fails, with no session", role: next, starts: true},
		{name: "a start that fails in the same role", kept: session, role: last, starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			held := h.claim()
			held.Role, held.State, held.Session = last, StateQueued, tc.kept
			held.SessionRun.ServesAs, held.SessionRun.RoleType, held.SessionRun.Backend = claim.RoleReviewer, lastType, runtime.BackendCodex
			if _, err := h.store.PutClaim(h.ctx, held); err != nil {
				t.Fatal(err)
			}
			h.restart()
			refuse := func(context.Context) error { return errBoom }
			h.rt.OnSpawn, h.rt.OnResume = refuse, refuse
			if before := h.claim(); before.Role != last || before.ServedRole() != claim.RoleReviewer || before.Session != tc.kept {
				t.Fatalf("setup: the worker has role %s, serves as %q and holds session %q", before.Role, before.ServedRole(), before.Session)
			}
			if tc.starts {
				if err := h.m.StartTaskProcessInRole(h.ctx, tc.role, "", false, EndsWithIssue, nil); !errors.Is(err, errBoom) {
					t.Fatalf("the start answered %v, want the runtime's refusal", err)
				}
			} else if err := h.m.EndIncompatibleTaskSession(h.ctx, h.claim(), EndsWithIssue, tc.role, "the task runs as another role"); err != nil {
				t.Fatal(err)
			}
			wantServes, wantType := claim.Role(""), ""
			if tc.role == last {
				wantServes = claim.RoleReviewer
			}
			if tc.role == last && tc.starts {
				wantType = lastType
			}
			for where, got := range map[string]Claim{"the worker": h.claim(), "its stored row": h.store.load(h.token)} {
				if got.Role != tc.role || got.ServedRole() != wantServes || got.SessionRun.RoleType != wantType {
					t.Errorf("%s has role %s, serves as %q and has role type %q; want %s, %q and %q",
						where, got.Role, got.ServedRole(), got.SessionRun.RoleType, tc.role, wantServes, wantType)
				}
				if left := tc.kept != "" && (tc.role != last || !tc.starts); left &&
					(got.Abandoned.Session != tc.kept || got.Abandoned.Role != last || got.Abandoned.Backend != runtime.BackendCodex) {
					t.Errorf("%s says of the session it left %+v; want %s as %s on %s", where, got.Abandoned, tc.kept, last, runtime.BackendCodex)
				}
			}
		})
	}
}

func TestAStartWithARecoveryNoticeIsBuiltWithoutWhatTheLastRoleServedAs(t *testing.T) {
	t.Parallel()
	const last, next, lastType = claim.Role("auditor"), claim.Role("scribe"), "review"
	for _, tc := range []struct {
		name     string
		role     claim.Role
		serves   claim.Role
		roleType string
	}{
		{name: "another role", role: next},
		{name: "the same role", role: last, serves: claim.RoleReviewer, roleType: lastType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			held := h.claim()
			held.Role, held.State, held.Session = last, StateQueued, ""
			held.SessionRun.ServesAs, held.SessionRun.RoleType = claim.RoleReviewer, lastType
			if _, err := h.store.PutClaim(h.ctx, held); err != nil {
				t.Fatal(err)
			}
			h.restart()
			if err := h.m.StartTaskProcessWithRecoveryNotice(h.ctx, tc.role, "", false, EndsWithIssue,
				func(Claim) bool { return true }, func(context.Context, string) error { return nil }, nil); err != nil {
				t.Fatal(err)
			}
			built := h.specs.last(t)
			if built.Role != tc.role || built.ServedRole() != tc.serves || built.SessionRun.RoleType != tc.roleType {
				t.Errorf("the worker is built as %s, serves as %q and has role type %q; want %s, %q and %q",
					built.Role, built.ServedRole(), built.SessionRun.RoleType, tc.role, tc.serves, tc.roleType)
			}
		})
	}
}

func TestAnIncompatibleTaskSessionClearsOnlyAtItsRoleEpoch(t *testing.T) {
	t.Parallel()
	const why = "the confirmed task uses another model"
	const nextRole = claim.RoleTester
	for _, tc := range []struct {
		name       string
		lostAnswer bool
	}{
		{name: "a newer role answer reaches the store before the clear"},
		{name: "the clear lands and its answer is lost", lostAnswer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.upOn(session)
			role := string(h.token)
			holder := notify.Holder{Epoch: 5, Side: notify.RoleService}
			var losses []lostSession
			h.deps.RoleHolder = func(context.Context, string) (notify.Holder, error) { return holder, nil }
			h.deps.SessionLost = func(c Claim, cause SessionLoss, detail string) {
				losses = append(losses, lostSession{claim: c, cause: cause, detail: detail})
			}
			h.store.setHold(sessionID(session), clearTaker)
			h.restart()
			before := h.claim()
			stopCount, probeCount := len(h.calls("Stop")), len(h.calls("Probe"))
			var lost error
			if tc.lostAnswer {
				lost = dialFailure(t)
				h.store.onPut = func(c Claim) {
					if c.Session == "" {
						h.store.lostAnswer = lost
					}
				}
			} else {
				h.store.epochRead = func() { h.store.epochs[role], h.store.epochRead = 6, nil }
			}

			err := h.m.EndIncompatibleTaskSession(h.ctx, before, EndsWithIssue, nextRole, why)
			if tc.lostAnswer {
				if !errors.Is(err, lost) || h.store.load(h.token).Session != "" {
					t.Fatalf("replacement = %v, stored session %q, want the clear to land with its answer lost", err, h.store.load(h.token).Session)
				}
			} else {
				var superseded *SupersededError
				if !errors.As(err, &superseded) || superseded.Epoch != 5 || superseded.Highest != 6 {
					t.Fatalf("replacement = %v, want the store to refuse epoch 5 after seeing 6", err)
				}
				stored := h.store.load(h.token)
				if stored.Session != before.Session || stored.Role != before.Role || stored.State != before.State || !stored.ProcessEndedAt().IsZero() {
					t.Fatalf("the store accepted part of the refused write: session %q, role %s, state %s, end %s",
						stored.Session, stored.Role, stored.State, stored.ProcessEndedAt())
				}
			}
			if memory := h.claim(); memory.Session != before.Session || memory.Role != before.Role || len(losses) != 0 {
				t.Fatalf("the unconfirmed clear left session %q, role %s and %d loss notices; want the old session and role with no notice",
					memory.Session, memory.Role, len(losses))
			}

			wantEpoch := uint64(7)
			if tc.lostAnswer {
				wantEpoch = 5
				var replayedEpoch uint64
				h.store.lostAnswer = nil
				h.store.onPut = func(c Claim) { replayedEpoch = c.ClearedAtEpoch }
				err = h.m.TakeReadmission(h.ctx, Readmission{Issue: "LEGION-208", Seq: 1})
				h.store.onPut = nil
				if replayedEpoch != wantEpoch {
					t.Fatalf("repair used epoch %d, want the original answer's epoch %d", replayedEpoch, wantEpoch)
				}
			} else {
				holder.Epoch = wantEpoch
				err = h.m.EndIncompatibleTaskSession(h.ctx, before, EndsWithIssue, nextRole, why)
			}
			if err != nil {
				t.Fatalf("retry the clear: %v", err)
			}
			for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
				if c.Session != "" || c.Role != nextRole || c.State != StateQueued || c.Abandoned.Session != before.Session ||
					c.Generation != before.Generation || c.Locator == nil || c.Locator.Incarnation != before.Locator.Incarnation ||
					c.ProcessEnded.Generation != before.Generation || c.ProcessEnded.ObservedAt.IsZero() || c.ClearedAtEpoch != 0 {
					t.Fatalf("the retried clear changed the old session's report identity or failed to leave it: %+v", c)
				}
			}
			epoch, err := h.store.HighestRoleEpoch(h.ctx, role)
			if err != nil || epoch != wantEpoch {
				t.Fatalf("the role's epoch = %d, %v, want %d", epoch, err, wantEpoch)
			}
			stops, probes := h.calls("Stop")[stopCount:], h.calls("Probe")[probeCount:]
			wantCalls := 2
			if tc.lostAnswer {
				wantCalls = 1
			}
			if len(stops) != wantCalls || len(probes) != wantCalls {
				t.Fatalf("the replacement called stop %d times and probe %d times, want %d of each", len(stops), len(probes), wantCalls)
			}
			for _, call := range append(stops, probes...) {
				if call.Locator.Claim != before.Token || call.Locator.Incarnation != before.Locator.Incarnation {
					t.Fatalf("%s addressed %+v, want only the recorded process %s", call.Method, call.Locator, before.Locator.Incarnation)
				}
			}
			if len(losses) != 1 || losses[0].claim.Token != before.Token || losses[0].claim.Generation != before.Generation ||
				losses[0].claim.Abandoned.Session != before.Session || losses[0].claim.Role != nextRole ||
				losses[0].cause != SessionLossTaskModelChanged || losses[0].detail != why {
				t.Fatalf("replacement loss notices = %+v, want one for the old session and process generation", losses)
			}
		})
	}
}
