package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestADeliveryOverwriteCannotProveAnEarlierCombinedReset(t *testing.T) {
	for _, agent := range []plan.AgentID{"", "implementer:k"} {
		t.Run(string(agent), func(t *testing.T) {
			h := readyHarness(t)
			h.conn.FailPrompt(busyRefusal())
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing, Generation: 7, Agent: agent})
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.conn.FailPrompt(nil)
			sent := h.prompts()
			if len(sent) != 2 {
				t.Fatalf("setup: prompts=%d, want two sends", len(sent))
			}
			h.openUpdate(testRound, testReasons)
			s := &resultCheckpointStore{memStore: h.store}
			h.m.deps.Store = s
			first := StreamPromptResult{Claim: h.token, DeliveryID: sent[0].DeliveryID, SendID: sent[0].SendID,
				AgentInvoked: true, Status: shimwire.PromptStatusCompleted, Error: "overloaded", HTTPStatus: 529}
			second := first
			second.SendID, second.Error, second.HTTPStatus = sent[1].SendID, "", 0
			if c := h.store.load(h.token); c.SessionAgent != "" || c.Pending.Agent != agent {
				t.Fatalf("setup: SessionAgent=%q pending agent=%q, want only the pending agent", c.SessionAgent, c.Pending.Agent)
			}
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			if err := h.handle(first); err == nil || s.reads != 1 {
				t.Fatalf("setup: A's provider checkpoint was not refused and rebuilt: reads=%d err=%v", s.reads, err)
			}
			h.advance(testProbe)
			attempted := 0
			s.full = func(c Claim, d Delivery) error {
				if d.ConfirmedAt.IsZero() {
					return nil
				}
				if c.ProviderErrorRun == 0 {
					attempted++
				}
				return errBoom
			}
			if err := h.handle(second); !errors.Is(err, errBoom) || attempted == 0 {
				t.Fatalf("setup: B did not attempt its uncommitted combined reset: attempts=%d err=%v", attempted, err)
			}
			c := h.store.load(h.token)
			if c.SessionAgent != agent || c.ProviderErrorRun != 0 || !c.Pending.ConfirmedAt.IsZero() {
				t.Fatalf("setup: B stored more than its session agent: %+v", c)
			}
			h.m.mu.Lock()
			d := *h.m.claim.Pending
			d.ConfirmedAt, d.Ran = c.Pending.ConfirmedAt, false
			err := h.m.putDelivery(h.ctx, d)
			h.m.unlock()
			if err != nil {
				t.Fatalf("setup: later delivery-only overwrite failed: %v", err)
			}
			c = h.store.load(h.token)
			if c.ProviderErrorRun != 0 || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || c.Pending.Ran {
				t.Fatalf("setup: the overwrite changed the claim or stored B's confirmation: %+v", c)
			}
			s.full = func(Claim, Delivery) error { return checkRefusal() }
			s.read = func() (bool, error) { return false, errBoom }
			if err := h.handle(h.sweepEvent()); err == nil || h.m.rereadOwed == "" {
				t.Fatalf("setup: repair did not leave unread recovery: %v", err)
			}
			h.must(first)
			s.full, s.read = nil, nil
			h.advance(2 * testProbe)
			c = h.store.load(h.token)
			if c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("delivery overwrite retroactively proved the combined reset: run=%d pending=%+v, want run/retries 1/1", c.ProviderErrorRun, c.Pending)
			}
		})
	}
}
