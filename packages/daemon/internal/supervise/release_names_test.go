package supervise

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestARefusedClaimWriteFreesNoNameOfARelease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.withSecrets()
	h.reach(StateReady)
	h.must(RequestEnd{Claim: h.token})
	h.must(RequestFreshSession{Claim: h.token, By: AskedByOperator})
	held := h.store.heldBy(h.token)
	if held == 0 {
		t.Fatal("the claim holds no name of the session it abandoned, so a release would free nothing")
	}

	h.store.fail("PutClaim", errors.New("the database refused the claim write"))
	if released, err := h.m.ReleaseNames(h.ctx); err == nil {
		t.Fatalf("the release with its claim write refused = %+v, want the refusal", released)
	}
	h.store.fail("PutClaim", nil)
	if got := h.store.heldBy(h.token); got != held {
		t.Fatalf("the claim holds %d names after the release's claim write was refused, want the %d it held: the release freed names while its claim's record still says it freed nothing", got, held)
	}
	if a := h.store.load(h.token).Abandoned; !a.Released.IsZero() {
		t.Fatalf("the stored claim's abandoned session is %+v after the refusal, want it not released", a)
	}
	if a := h.m.View().Claim.Abandoned; !a.Released.IsZero() {
		t.Fatalf("the machine's claim marks its abandoned session released, %+v, after the store refused the write", a)
	}

	released, err := h.m.ReleaseNames(h.ctx)
	if err != nil || len(released.Freed) != held || released.Abandoned != session {
		t.Fatalf("the release run again = %+v, %v; want all %d names freed and %s marked released", released, err, held, session)
	}
	if got := h.store.heldBy(h.token); got != 0 {
		t.Fatalf("the claim holds %d names after the release run again, want none", got)
	}
	stored, memory := h.store.load(h.token).Abandoned, h.m.View().Claim.Abandoned
	if stored.Released.IsZero() || !stored.Released.Equal(memory.Released) {
		t.Fatalf("the abandoned session is released at %v in the store and %v in memory, want one time in both", stored.Released, memory.Released)
	}
}

func TestAReleaseMarksTheSessionWhoseNamesItFrees(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*harness, error){
		"the store took the replacement and its answer was lost": func(h *harness, err error) { h.store.lostAnswer = err },
		"the store did not take the replacement":                 func(h *harness, err error) { h.store.fail("PutClaim", err) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, controllerClaim())
			h.withSecrets()
			earlier, old := agedSession(h.clock.Now(), 2*time.Hour), agedSession(h.clock.Now(), time.Hour)
			const oldFile = "/state/sessions/old.jsonl"
			h.upOn(earlier)
			h.must(RequestFreshSession{Claim: h.token, By: AskedByOperator})
			h.connect()
			h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: old, SessionFile: oldFile,
				CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
			h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: old})
			if a := h.store.load(h.token).Abandoned; a.Session != earlier || !a.Released.IsZero() {
				t.Fatalf("UNKNOWN: the claim left %+v behind, want %s with its names held, or this case tests nothing", a, earlier)
			}

			h.withSessionAge(time.Minute)
			lose(h, dialFailure(t))
			if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
				t.Fatal("UNKNOWN: the write of the replacement was answered, so this case tests nothing")
			}
			lose(h, nil)
			released, err := h.m.ReleaseNames(h.ctx)
			if err != nil {
				t.Fatalf("the release while the replacement waits = %v", err)
			}
			for where, a := range map[string]AbandonedSession{"store": h.store.load(h.token).Abandoned, "memory": h.m.View().Claim.Abandoned} {
				if a.Session != old || a.Released.IsZero() || released.Abandoned != old {
					t.Fatalf("the release marked %q, and the %s has %+v; want %s marked released in both", released.Abandoned, where, a, old)
				}
			}
			if held := h.store.heldBy(h.token); held != 0 {
				t.Fatalf("the claim holds %d names, though its session %s is marked released", held, old)
			}
		})
	}
}

type unlistedAnswer struct{}

func (unlistedAnswer) Error() string {
	return "the broker's answer is longer than the 8388608 bytes the daemon reads of one, so it names more enrollments than it can list"
}
func (unlistedAnswer) UnlistedCarry() bool { return true }

type lostAnswerStore struct{ Store }

func (s lostAnswerStore) ReleaseHolds(ctx context.Context, c Claim, holds []Hold) ([]Hold, bool, error) {
	if _, _, err := s.Store.ReleaseHolds(ctx, c, holds); err != nil {
		return nil, false, err
	}
	return nil, false, cutAfterTheBegin
}

func TestAReleaseWhoseAnswerIsLostLeavesNoFreedNameCached(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	const second = "/state/sessions/second.jsonl"
	earlier := Hold{Kind: HoldFileName, Name: "implementer.jsonl"}
	for _, lost := range []bool{false, true} {
		name := "the release's answer delivered"
		if lost {
			name = "the release's answer lost"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			var counted *countingStore
			if lost {
				counted = &countingStore{Store: h.store}
				h.deps.Store = lostAnswerStore{counted}
				h.start(h.store.load(h.token))
			}
			h.reach(StateReady)
			h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: second,
				CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
			attempted := 0
			if lost {
				attempted = counted.mark()
			}
			_, err := h.m.ReleaseNames(h.ctx)
			if (err != nil) != lost {
				t.Fatalf("the release = %v, want an error only when its answer is lost", err)
			}
			if lost {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the release whose answer the bound cut = %v, want the cut", err)
				}
				if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"ReleaseHolds"}) {
					t.Fatalf("the release asked for %v, want one ReleaseHolds: a second try would answer the names freed as none", asked)
				}
			}
			if holder, held := h.store.holdOf(earlier); held {
				t.Fatalf("%s is still held for %s after the release committed", earlier.Name, holder)
			}
			if holders, err := h.store.HoldSessions(h.ctx, "", other, []Hold{earlier}); err != nil || len(holders) != 1 || holders[0] != other {
				t.Fatalf("another claim's hold of the freed %s = %v, %v; want it %s's", earlier.Name, holders, err, other)
			}
			err = h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
				CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
			if refusal := (claim.Refusal{}); !errors.As(err, &refusal) {
				t.Fatalf("the re-registration of %s, whose name %s now holds, = %v, want the hold's refusal", sessionFile, other, err)
			}
		})
	}
}
