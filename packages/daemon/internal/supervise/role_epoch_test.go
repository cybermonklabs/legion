package supervise

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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
	case c.State == StateFailed:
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
		errors.New("the role service answered unavailable"),
		errors.New("the role service's answer cannot be read"),
		errors.New("the role service did not answer"),
		errors.New("the role service answered not_allowed"),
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

func TestTheDaemonsImageStatesTheRoleRulesOfThisBuild(t *testing.T) {
	t.Parallel()
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "docker", "worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	image := string(dockerfile[strings.LastIndex(string(dockerfile), "\nFROM "):])
	stated := regexp.MustCompile(`(?m)^ARG ROLE_RULES=(.*)\nLABEL org\.cybermonklabs\.envoy\.role-rules=\$\{ROLE_RULES\}$`).FindStringSubmatch(image)
	if len(stated) != 2 || stated[1] != strconv.Itoa(RoleRules) {
		t.Fatalf("the last stage of worker.Dockerfile states the role rules %q, want %d", stated, RoleRules)
	}
}
