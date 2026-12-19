package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/apihealth"
)

func r1Reporters(h *harness) func() {
	ids := []apihealth.Identity{
		{Claim: "reporter-a", Session: "a", Generation: 1, Incarnation: "a", PodUID: "pod-a"},
		{Claim: "reporter-b", Session: "b", Generation: 1, Incarnation: "b", PodUID: "pod-b"},
	}
	return func() {
		for _, id := range ids {
			h.deps.ContactHealth.Contact(h.clock.Now(), id, true)
		}
	}
}

func r1Recover(h *harness, report func()) {
	report()
	for _, id := range []apihealth.Identity{
		{Claim: "reporter-a", Session: "a", Generation: 1, Incarnation: "a", PodUID: "pod-a"},
		{Claim: "reporter-b", Session: "b", Generation: 1, Incarnation: "b", PodUID: "pod-b"},
	} {
		h.deps.ContactHealth.Remove(h.clock.Now(), id)
	}
}

func TestR1RegistrationCredit(t *testing.T) {
	for _, row := range []struct {
		name     string
		episodes []time.Duration
		total    time.Duration
	}{
		{"two_fifty_five_minute_episodes", []time.Duration{55 * time.Minute, 55 * time.Minute}, 110 * time.Minute},
		{"uncapped_three_hour_episode", []time.Duration{3 * time.Hour}, 3 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := r1LeaseHarness(t)
			h.reach(StateRegistered)
			origin := h.clock.Now()
			report := r1Reporters(h)
			report()
			for i, duration := range row.episodes {
				if i > 0 {
					h.advance(2 * time.Minute)
					report()
				}
				h.advance(duration)
				r1Recover(h, report)
				h.register()
				h.wantCalls("Suspend", 0)
				h.wantBudgets(Budgets{})
			}
			due := origin.Add(66*time.Minute + row.total)
			h.advance(due.Sub(h.clock.Now()) - time.Nanosecond)
			h.wantCalls("Suspend", 0)
			h.advance(time.Nanosecond)
			h.wantCalls("Suspend", 1)
			h.wantBudgets(Budgets{LaunchFailures: 1})
		})
	}
	t.Run("clipped_credit_is_not_added_twice", func(t *testing.T) {
		h := r1LeaseHarness(t)
		report := r1Reporters(h)
		report()
		h.clock.setNow(epoch.Add(10 * time.Minute))
		h.deps.ContactHealth.Reconcile(h.clock.Now())
		h.reach(StateShimConnected)
		origin := h.clock.Now()
		h.advance(20 * time.Minute)
		r1Recover(h, report)
		for range 5 {
			h.register()
		}
		h.advance(origin.Add(86*time.Minute - time.Nanosecond).Sub(h.clock.Now()))
		h.wantCalls("Suspend", 0)
		h.advance(time.Nanosecond)
		h.wantCalls("Suspend", 1)
	})
	t.Run("pending_evidence_has_absolute_end", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateRegistered)
		old := r1Timer(t, h.m, TimerRegistration)
		h.clock.setNow(epoch.Add(66*time.Minute - 40*time.Second))
		health := h.deps.ContactHealth
		health.Probe(h.clock.Now(), true)
		h.clock.setNow(epoch.Add(66 * time.Minute))
		health.Probe(h.clock.Now(), false)
		h.must(old)
		h.wantCalls("Suspend", 0)
		// A new good probe cannot turn the already-granted 95-second edge into another grace.
		h.clock.setNow(epoch.Add(66*time.Minute + 54*time.Second))
		health.Probe(h.clock.Now(), true)
		h.advance(time.Second)
		h.wantCalls("Suspend", 1)
	})
	t.Run("healthy_quiet_does_not_extend", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateRegistered)
		report := r1Reporters(h)
		for range 132 {
			h.advance(30 * time.Second)
			report()
		}
		h.wantCalls("Suspend", 1)
		h.wantBudgets(Budgets{LaunchFailures: 1})
	})
}

func TestR1LeaseCredit(t *testing.T) {
	h := r1LeaseHarness(t)
	h.reach(StateWorking)
	report := r1Reporters(h)
	report()
	h.advance(3 * time.Hour)
	h.wantCalls("Suspend", 0)
	r1Recover(h, report)
	h.advance(time.Hour - time.Nanosecond)
	h.wantCalls("Suspend", 0)
	h.advance(time.Nanosecond)
	h.wantCalls("Suspend", 1)
	h.wantBudgets(Budgets{Deaths: 1, LaunchFailures: 1})
}
