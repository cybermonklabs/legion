package supervise

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func TestScrapeDoesNotWaitForMachineLock(t *testing.T) {
	t.Parallel()
	gate := NewRefreshGate(wakeRate)
	h := pacedHarness(t, wakeRate, func(d *Deps) { d.RefreshGate = gate })
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep", Credit: gate.Admit()})
	waiting := h.wantWaitingWake(WakePluginRefresh)
	var states []string
	for _, state := range allStates {
		states = append(states, string(state))
	}
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Roles: []string{"implementer"}, ClaimStates: states})
	r.RegisterClaims(func() []metrics.ClaimSnapshot {
		c := h.m.Published()
		return []metrics.ClaimSnapshot{{Role: string(c.Role), State: string(c.State)}}
	})
	during := make(chan string, 1)
	h.rt.HoldResume(func() {
		h.rt.HoldResume(nil)
		done := make(chan string, 1)
		go func() {
			w := httptest.NewRecorder()
			r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
			done <- w.Body.String()
		}()
		select {
		case body := <-done:
			during <- body
		case <-time.After(time.Second):
			during <- ""
		}
	})
	h.advance(waiting.At.Sub(h.clock.Now()))
	select {
	case body := <-during:
		if body == "" {
			t.Fatal("the scrape waited on the relaunch's machine lock")
		}
		for _, state := range allStates {
			want := fmt.Sprintf(`legion_live_claims{project="TEST",role="implementer",state="%s"} 1`, state)
			if strings.Contains(body, "\n"+want+"\n") {
				return
			}
		}
		t.Fatal("the scrape returned no live claim")
	default:
		t.Fatal("the relaunch never reached the held runtime call")
	}
}
