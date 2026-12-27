package supervise

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const newerSession, newerSessionFile = "ses_after_forget", "/state/sessions/after-forget.jsonl"

func stoppedHarness(t *testing.T, h *harness) *harness {
	t.Helper()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)
	if c := h.claim(); c.Session != session || c.Locator != nil {
		t.Fatalf("fixture: the ended claim records session %q and locator %v, want %s and none", c.Session, c.Locator, session)
	}
	return h
}

func (h *harness) registerNewer() {
	h.t.Helper()
	h.launch()
	h.joinNewer()
}

func (h *harness) joinNewer() {
	h.t.Helper()
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: newerSession, SessionFile: newerSessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
}

func wantForgotten(t *testing.T, where string, c Claim) {
	t.Helper()
	if c.Session != "" || c.SessionFile != "" {
		t.Fatalf("%s records session %q in %q, want none", where, c.Session, c.SessionFile)
	}
	if a := c.Abandoned; a.Session != session || a.SessionFile != sessionFile || !a.NoHandover || !a.Released.IsZero() {
		t.Fatalf("%s abandoned %+v, want %s kept with its file, no handover, and its names not released", where, a, session)
	}
}

func TestForgettingAStoppedClaimsSessionStartsNothing(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(*harness){
		"a session the daemon ended": func(h *harness) { stoppedHarness(h.t, h) },
		"a stopped agent": func(h *harness) {
			h.reach(StateIdle)
			h.must(RequestStop{Claim: h.token, By: AskedByController})
			h.wantState(StateQueued)
		},
		"a failed claim": func(h *harness) {
			h.reach(StateReady)
			h.must(RequestEnd{Claim: h.token})
			c := h.store.load(h.token)
			c.State, c.Failure, c.FailureCause, c.FailedAt = StateFailed, "launch failures ran out", CauseDied, epoch
			c.Budgets.LaunchFailures = 2
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				h.t.Fatal(err)
			}
			h.restart()
			h.wantState(StateFailed)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			stop(h)
			before, held := h.claim(), h.store.heldBy(h.token)
			calls, prompts := len(h.rt.Calls()), len(h.prompts())

			forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, session)
			if err != nil || forgotten != session {
				t.Fatalf("the forget = %q, %v; want %s", forgotten, err, session)
			}

			wantForgotten(t, "the machine's claim", h.claim())
			wantForgotten(t, "the stored claim", h.store.load(h.token))
			after := h.claim()
			if after.State != before.State || after.Generation != before.Generation || after.Failure != before.Failure {
				t.Fatalf("the forget moved the claim from %s at %d (%q) to %s at %d (%q)",
					before.State, before.Generation, before.Failure, after.State, after.Generation, after.Failure)
			}
			if !reflect.DeepEqual(after.Budgets, before.Budgets) || !reflect.DeepEqual(after.LaunchFailureTimes, before.LaunchFailureTimes) {
				t.Fatalf("the forget moved the budgets from %+v to %+v", before.Budgets, after.Budgets)
			}
			if got := h.store.heldBy(h.token); got != held {
				t.Fatalf("the claim holds %d session names after the forget, want the %d it held", got, held)
			}
			h.advance(h.deps.Timeouts.Probe)
			if got := len(h.rt.Calls()); got != calls {
				t.Fatalf("the forget made %d runtime calls, want none: %+v", got-calls, h.rt.Calls()[calls:])
			}
			if got := len(h.prompts()); got != prompts {
				t.Fatalf("the forget sent %d prompts, want none", got-prompts)
			}
		})
	}
}

func TestTheStartAfterAForgetSpawnsANewSessionAndKeepsTheOldOnesHandoverOff(t *testing.T) {
	t.Parallel()
	h := stoppedHarness(t, newHarness(t))
	if _, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil {
		t.Fatal(err)
	}
	h.restart()
	resumes, spawns := len(h.calls("Resume")), len(h.calls("Spawn"))

	h.registerNewer()

	if got := len(h.calls("Resume")); got != resumes {
		t.Fatalf("the start after the forget resumed a session %d times, want none", got-resumes)
	}
	if got := len(h.calls("Spawn")); got != spawns+1 {
		t.Fatalf("the start after the forget spawned %d times, want once", got-spawns)
	}
	c := h.store.load(h.token)
	if c.Session != newerSession || c.Abandoned.Session != session || !c.Abandoned.NoHandover {
		t.Fatalf("the started claim records %q, abandoned %+v; want %s, and %s with no handover", c.Session, c.Abandoned, newerSession, session)
	}

	if lost := h.specs.last(t).SessionLost; lost != "" {
		t.Fatalf("the launch after the forget is told its session was lost (%s), which names the one left behind", lost)
	}

	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: newerSession})
	for _, task := range []string{"the first task", "the next task"} {
		sent := len(h.prompts())
		h.must(RequestDeliver{Claim: h.token, Task: task})
		if got := h.wantPrompts(sent + 1)[sent].Message; got != task {
			t.Fatalf("after the forget %s reads %q, want the task alone, with nothing of the session left behind", task, got)
		}
		h.must(StreamTurnStart{Claim: h.token})
		h.must(StreamTurnEnd{Claim: h.token})
	}
	if a := h.store.load(h.token).Abandoned; a.Session != session || a.SessionFile != sessionFile || !a.NoHandover || !a.Released.IsZero() {
		t.Fatalf("after its tasks the claim abandoned %+v; want %s kept with its file, no handover, and its names not released", a, session)
	}
}

func TestAnInterruptionOfTheSessionAfterAForgetIsStillToldToIt(t *testing.T) {
	t.Parallel()
	h := stoppedHarness(t, newHarness(t))
	if _, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil {
		t.Fatal(err)
	}
	h.registerNewer()
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: newerSession})
	sent := len(h.prompts())
	h.must(RequestDeliver{Claim: h.token, Task: "the first task"})
	h.must(StreamTurnStart{Claim: h.token})

	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.joinNewer()
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: newerSession})

	if got, want := h.wantPrompts(sent + 2)[sent+1].Message, interruptedTask(h.claim().EndedWork.Cause)+"the first task"; got != want {
		t.Fatalf("the interrupted task was sent again as %q, want %q", got, want)
	}
}

func TestAForgetAskedAgainAnswersItsReceiptAndLeavesANewerSessionAlone(t *testing.T) {
	t.Parallel()
	h := stoppedHarness(t, newHarness(t))
	if _, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil {
		t.Fatal(err)
	}
	again := func(when string) {
		t.Helper()
		before := len(h.store.history())
		if forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil || forgotten != session {
			t.Fatalf("the forget asked again %s = %q, %v; want its receipt", when, forgotten, err)
		}
		if got := len(h.store.history()); got != before {
			t.Fatalf("the forget asked again %s wrote %d claims, want none", when, got-before)
		}
	}
	again("at once")
	h.restart()
	again("after a restart")
	h.registerNewer()
	again("with a newer session running")
	if c := h.claim(); c.Session != newerSession || c.State != StateRegistered {
		t.Fatalf("the repeated forget left the claim %s on %q, want registered on %s", c.State, c.Session, newerSession)
	}

	if _, err := h.m.ForgetSession(h.ctx, AskedByController, newerSession); !refusedForget(err) {
		t.Fatalf("the forget of the running session = %v, want a refusal", err)
	}
	h.must(RequestEnd{Claim: h.token})
	if _, err := h.m.PrepareAskedRetry(h.ctx, AskedByOperator, true); err != nil {
		t.Fatal(err)
	}
	if a := h.store.load(h.token).Abandoned; a.Session != newerSession || a.NoHandover {
		t.Fatalf("an ordinary replacement abandoned %+v, want %s with its handover on", a, newerSession)
	}
	if _, err := h.m.ForgetSession(h.ctx, AskedByController, session); !refusedForget(err) {
		t.Fatalf("the forget of a session a later replacement took the place of = %v, want a refusal", err)
	}
}

func refusedForget(err error) bool {
	var refused *RefusedError
	return errors.As(err, &refused) && refused.Request == "forget-session"
}

func TestAForgetIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	ended := func(change func(*Claim)) func(*harness) {
		return func(h *harness) {
			stoppedHarness(h.t, h)
			c := h.store.load(h.token)
			change(&c)
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				h.t.Fatal(err)
			}
			h.start(h.store.load(h.token))
		}
	}
	for name, tc := range map[string]struct {
		expected string
		set      func(*harness)
	}{
		"another session is named": {newerSession, func(h *harness) { stoppedHarness(h.t, h) }},
		"no session is named":      {"", func(h *harness) { stoppedHarness(h.t, h) }},
		"the claim records none":   {session, func(*harness) {}},
		"the agent is idle":        {session, func(h *harness) { h.reach(StateIdle) }},
		"the agent is in a turn":   {session, func(h *harness) { h.reach(StateWorking) }},
		"a launch is under way":    {session, func(h *harness) { stoppedHarness(h.t, h).launch() }},
		"a start is owed":          {session, ended(func(c *Claim) { c.StartOwedSince, c.StartOwedGeneration = epoch, c.Generation })},
		"a task waits for the role": {session, func(h *harness) {
			stoppedHarness(h.t, h).must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
		}},
		"a process is not confirmed stopped": {session, func(h *harness) {
			h.reach(StateIdle)
			h.rt.FailRelease(errors.New("the runtime did not answer"))
			h.exit()
			h.wantState(StateQueued)
			if !h.m.stopUnconfirmed {
				h.t.Fatal("fixture: the exit whose release failed left its stop confirmed")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			tc.set(h)
			before, stored, calls := h.claim(), h.store.load(h.token), len(h.rt.Calls())

			if forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, tc.expected); !refusedForget(err) {
				t.Fatalf("the forget = %q, %v; want a forget-session refusal", forgotten, err)
			}
			if after := h.claim(); !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused forget changed the claim from\n%+v to\n%+v", before, after)
			}
			if after := h.store.load(h.token); !reflect.DeepEqual(after, stored) {
				t.Fatalf("the refused forget changed the row from\n%+v to\n%+v", stored, after)
			}
			if got := len(h.rt.Calls()); got != calls {
				t.Fatalf("the refused forget made %d runtime calls, want none", got-calls)
			}
		})
	}
}

func TestAForgetTheStoreNeverTookIsNotClaimed(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{
		"the write never began":     cutBeforeTheBegin,
		"the store refused the row": &RowRefusedError{Rule: RuleJSONEncode},
		"every try rolled back":     cutAfterTheBegin,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := stoppedHarness(t, newHarness(t))
			h.store.fail("PutClaim", failure)
			if forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, session); err == nil {
				t.Fatalf("the forget with its write failed = %q, want the failure", forgotten)
			}
			h.store.fail("PutClaim", nil)
			if c := h.store.load(h.token); c.Session != session || c.Abandoned.Session != "" {
				t.Fatalf("the row records %q, abandoned %+v; want %s and none", c.Session, c.Abandoned, session)
			}
			if c := h.claim(); c.Session != session {
				t.Fatalf("the machine's claim records %q after a write that never landed, want %s", c.Session, session)
			}
			if forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil {
				if !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the forget asked again = %q, %v; want its receipt, or a wait for the row to be read again", forgotten, err)
				}
				h.advance(h.deps.Timeouts.Probe)
				if _, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil {
					t.Fatalf("the forget asked again once the row was read = %v, want its receipt", err)
				}
			}
			wantForgotten(t, "the stored claim", h.store.load(h.token))
		})
	}
}

type putTry struct {
	lands bool
	err   error
}

type scriptedPutStore struct {
	Store
	tries []putTry
}

func (s *scriptedPutStore) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if len(s.tries) == 0 {
		return s.Store.PutClaim(ctx, c)
	}
	try := s.tries[0]
	s.tries = s.tries[1:]
	if try.lands {
		if _, err := s.Store.PutClaim(ctx, c); err != nil {
			return false, err
		}
	}
	return false, try.err
}

var commitUnknown error = begunCut{fmt.Errorf("%w: %w", pg.ErrCommitOutcomeUnknown, context.DeadlineExceeded)}

func scriptedHarness(t *testing.T, tries ...putTry) (*harness, *scriptedPutStore) {
	t.Helper()
	h := stoppedHarness(t, newHarness(t))
	scripted := &scriptedPutStore{Store: h.store, tries: tries}
	h.deps.Store = scripted
	h.start(h.store.load(h.token))
	return h, scripted
}

func TestAForgetWhoseCommitIsUnknownIsNeverUndoneByALaterWrite(t *testing.T) {
	t.Parallel()
	for name, tries := range map[string][]putTry{
		"both tries unknown, the first landed":                    {{true, commitUnknown}, {false, commitUnknown}},
		"both tries unknown, neither landed":                      {{false, commitUnknown}, {false, commitUnknown}},
		"the first unknown and landed, the second never began":    {{true, commitUnknown}, {false, cutBeforeTheBegin}},
		"the first unknown and lost, the second never began":      {{false, commitUnknown}, {false, cutBeforeTheBegin}},
		"the first unknown and landed, the second rolled back":    {{true, commitUnknown}, {false, cutAfterTheBegin}},
		"the first unknown and landed, the second's row refused":  {{true, commitUnknown}, {false, &RowRefusedError{Rule: RuleJSONEncode}}},
		"the first rolled back, the second unknown and landed":    {{false, cutAfterTheBegin}, {true, commitUnknown}},
		"the first rolled back, the second unknown and not there": {{false, cutAfterTheBegin}, {false, commitUnknown}},
	} {
		for later, write := range map[string]func(*harness) error{
			"the forget asked again": func(h *harness) error {
				_, err := h.m.ForgetSession(h.ctx, AskedByController, session)
				return err
			},
			"another write of the claim": func(h *harness) error { return h.m.Retree(h.ctx, "LEGION-300") },
			"the next start":             func(h *harness) error { h.registerNewer(); return nil },
		} {
			t.Run(name+", then "+later, func(t *testing.T) {
				t.Parallel()
				h, scripted := scriptedHarness(t, tries...)

				if forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, session); forgotten != "" || !errors.Is(err, ErrForgetUnconfirmed) {
					t.Fatalf("the forget whose answer was lost = %q, %v; want ErrForgetUnconfirmed", forgotten, err)
				}
				if len(scripted.tries) != 0 {
					t.Fatalf("fixture: %d of its tries were not made", len(scripted.tries))
				}
				if _, waits := h.m.writesWait(); waits {
					h.advance(h.deps.Timeouts.Probe)
				}
				if err := write(h); err != nil {
					t.Fatalf("%s = %v", later, err)
				}

				stored := h.store.load(h.token)
				if stored.Session == session || stored.Abandoned.Session != session || !stored.Abandoned.NoHandover {
					t.Fatalf("the row records %q, abandoned %+v; want %s left behind with no handover", stored.Session, stored.Abandoned, session)
				}
				if forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil || forgotten != session {
					t.Fatalf("the forget asked again = %q, %v; want its receipt", forgotten, err)
				}
			})
		}
	}
}

func TestAForgetAskedAgainAnswersNoReceiptUntilItsWriteIsStored(t *testing.T) {
	t.Parallel()
	lost := putTry{false, commitUnknown}
	h, _ := scriptedHarness(t, lost, lost, lost, lost, lost, lost)

	for ask := 1; ask <= 3; ask++ {
		if forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, session); forgotten != "" || !errors.Is(err, ErrForgetUnconfirmed) {
			t.Fatalf("ask %d with the store still failing = %q, %v; want ErrForgetUnconfirmed and no receipt", ask, forgotten, err)
		}
		if stored := h.store.load(h.token); stored.Session != session {
			t.Fatalf("fixture: the row records %q after ask %d, want the write not landed", stored.Session, ask)
		}
	}

	if forgotten, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil || forgotten != session {
		t.Fatalf("the ask once the store answers = %q, %v; want its receipt", forgotten, err)
	}
	wantForgotten(t, "the stored claim", h.store.load(h.token))
}

func TestAForgetReleasesNoNameAndAReleaseKeepsItsMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	stoppedHarness(t, h)
	held := h.store.heldBy(h.token)
	if _, err := h.m.ForgetSession(h.ctx, AskedByController, session); err != nil {
		t.Fatal(err)
	}
	if asked := broker.askedCarried(); len(asked) != 0 {
		t.Fatalf("the forget asked the broker %v, want no question", asked)
	}
	if a := h.store.load(h.token).Abandoned; !a.Released.IsZero() {
		t.Fatalf("the forget marked %+v released, and no name of it was", a)
	}

	released, err := h.m.ReleaseNames(h.ctx)
	if err != nil || released.Checked != CheckedByBroker || released.Abandoned != session || len(released.Freed) != held {
		t.Fatalf("the release after the forget = %+v, %v; want all %d names freed on the broker's word", released, err, held)
	}
	a := h.store.load(h.token).Abandoned
	if a.Released.IsZero() || !a.NoHandover {
		t.Fatalf("the abandoned session is %+v after the release, want it released and its handover still off", a)
	}
}
