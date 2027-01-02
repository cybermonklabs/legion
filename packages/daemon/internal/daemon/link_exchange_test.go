package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	exchangePullEight = "https://github.com/acme/widgets/pull/8"
	exchangePullNine  = "https://github.com/acme/widgets/pull/9"
)

func showExchangeLinks(rig *issueReconcileRig, key string, urls ...string) {
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	if rig.client.links == nil {
		rig.client.links = map[string][]dispatch.IssueLink{}
	}
	rig.client.links[key] = nil
	for _, url := range urls {
		rig.client.links[key] = append(rig.client.links[key], dispatch.IssueLink{URL: url})
	}
}

func exchangeLinkNumbers(t *testing.T, rig *issueReconcileRig, key string) []int {
	var n []int
	for _, l := range linksOf(t, rig, key) {
		n = append(n, l.Number)
	}
	slices.Sort(n)
	return n
}

// TestTwoIssuesExchangeTheirPullRequests replays three writes that swap two links.
// Dispatch never shows one link on both issues and every event reaches the daemon.
func TestTwoIssuesExchangeTheirPullRequests(t *testing.T) {
	none := func(*dispatch.IssueSummary) {}
	for _, c := range []struct {
		name            string
		between, boot   bool
		chain, unlinkIt bool
	}{
		{name: "control: a pass after each event", between: true},
		{name: "control: one pull request moves, the other leaves", chain: true},
		{name: "the pass runs after all three events"},
		{name: "the events wait, then a boot", boot: true},
		{name: "after all three events, then one of them unlinks", unlinkIt: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			a, b := reconcileRunning, reconcileWaiting
			for range 20 {
				rig.client.move(t, b, "title", none)
			}
			pass := func() linkDebtPass {
				got := rig.w.payLinkDebt(t.Context(), true)
				for rig.w.linkDebtYielded { // the loop of the daemon goes on with the rest after other work
					select {
					case <-rig.w.issueReconcileWake:
					default:
					}
					got = rig.w.payLinkDebt(t.Context(), false)
				}
				return got
			}
			write := func(key string, urls ...string) func() {
				showExchangeLinks(rig, key, urls...)
				event := rig.client.move(t, key, "external_links", none)
				return func() {
					rig.receiveWithTaskWorker(t, event)
					if c.between {
						pass()
					}
				}
			}
			write(a, exchangePullEight)()
			write(b, exchangePullNine)()
			pass()
			if x, y := exchangeLinkNumbers(t, rig, a), exchangeLinkNumbers(t, rig, b); !slices.Equal(x, []int{8}) || !slices.Equal(y, []int{9}) {
				t.Fatalf("before the exchange: %v and %v", x, y)
			}
			wantA, wantB := []int{9}, []int{8}
			one := write(a)
			if c.between {
				one()
			}
			two := write(b, exchangePullEight)
			if c.between {
				two()
			}
			three := func() {}
			if c.chain {
				wantA = nil
			} else {
				three = write(a, exchangePullNine)
				if c.between {
					three()
				}
			}
			if !c.between {
				if c.boot {
					if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				one()
				two()
				three()
			}
			var last linkDebtPass
			for range 4 {
				last = pass()
			}
			rig.w.wakeIssueRelist()
			rig.w.reconcileOwed(t.Context())
			rig.settleTaskAdmission(t)
			last = pass()
			x, y := exchangeLinkNumbers(t, rig, a), exchangeLinkNumbers(t, rig, b)
			t.Logf("ZR %s: Dispatch shows %v and %v, the record holds %v and %v after five passes, a gap's listing and every event; last pass %+v", c.name, wantA, wantB, x, y, last)
			if c.unlinkIt {
				write(a)()
				pass()
				t.Logf("ZR %s: now %v and %v", c.name, exchangeLinkNumbers(t, rig, a), exchangeLinkNumbers(t, rig, b))
				return
			}
			if !slices.Equal(x, wantA) || !slices.Equal(y, wantB) {
				t.Errorf("RED %s: the record never comes to what Dispatch shows", c.name)
			}
		})
	}
}
