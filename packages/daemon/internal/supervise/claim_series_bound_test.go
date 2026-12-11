package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func TestPastBoundTurnIsCountedOnce(t *testing.T) {
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Roles: []string{"controller"}})
	h := controllerUp(t)
	h.m.mu.Lock()
	h.m.ctx = metrics.With(h.m.ctx, r)
	h.m.mu.Unlock()
	start := h.inATurn()
	h.advance(turnBound + time.Minute)
	h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
	h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
	body := scrapeClaims(r)
	for _, sample := range []string{
		`legion_turns_total{outcome="past_bound",project="TEST",role="controller"} 1`,
		`legion_turn_seconds_count{project="TEST",role="controller"} 1`,
	} {
		if !strings.Contains(body, sample) {
			t.Errorf("missing %q", sample)
		}
	}
}
