package supervise

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestARequestForAnotherGenerationIsRefusedBeforeTheMachineWritesAnything(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		request func(generation uint64, session string) Event
	}{
		{"ready", func(generation uint64, session string) Event {
			return RequestReady{Claim: testToken, Generation: generation, Session: session}
		}},
		{"exit", func(generation uint64, session string) Event {
			return RequestExit{Claim: testToken, Generation: generation, Session: session, Reason: "phase complete"}
		}},
		{"ready for update", func(generation uint64, session string) Event {
			return PodUpdateSignalled{Claim: testToken, Generation: generation, Session: session, Round: "pod:round", Head: "head"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, counted := owedTurnStart(t)
			h.store.fail("PutClaim", nil)
			held := h.claim()
			attempted := counted.mark()

			err := h.handle(tc.request(held.Generation+1, held.Session))

			if !errors.Is(err, claim.StaleGeneration) {
				t.Fatalf("the %s for generation %d of a claim at %d returned %v, want the stale-generation refusal",
					tc.name, held.Generation+1, held.Generation, err)
			}
			if writes := counted.writes()[attempted:]; len(writes) != 0 {
				t.Fatalf("the refused %s made the writes %v, want none: the generation is checked before the machine repairs or settles anything", tc.name, writes)
			}
			h.m.mu.Lock()
			owed := h.m.owedWrite != nil
			h.m.mu.Unlock()
			if !owed {
				t.Fatal("the refused request cleared the owed write it did not make")
			}
		})
	}
}
