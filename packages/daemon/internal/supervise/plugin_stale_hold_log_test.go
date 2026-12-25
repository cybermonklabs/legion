package supervise

import (
	"log/slog"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	staleHoldLine = "supervise: the process speaks another plugin contract, so this daemon refuses its every legion call; the task waits for the process the refresh lane's relaunch starts"
	floorHoldLine = "supervise: a plugin floor holds the pending task back from this session's older plugin; it goes with the relaunch that brings a plugin at the floor"
)

func wantHoldLines(t *testing.T, h *harness, line string, attrs func(delivery string) map[string]string, deliveries ...string) {
	t.Helper()
	records := h.records.of(line)
	if len(records) != len(deliveries) {
		t.Fatalf("%q was written %d times, want once for each of the held deliveries %v", line, len(records), deliveries)
	}
	for i, r := range records {
		if r.level != slog.LevelInfo {
			t.Fatalf("%q is %s, want INFO", line, r.level)
		}
		for key, value := range attrs(deliveries[i]) {
			if got, ok := r.attr(key); !ok || got.String() != value {
				t.Fatalf("line %d of %q carries %s %v (present %v), want %s", i+1, line, key, got, ok, value)
			}
		}
	}
}

func TestATaskHeldForAStalePluginIsLoggedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	sent := len(h.prompts())
	registered := h.claim().PluginContract
	h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = refreshContract, true
	if registered == refreshContract {
		t.Fatalf("the claim registered on contract %d, the daemon's own: this test is of a stale claim", registered)
	}
	wantHeld := func(deliveries ...string) {
		t.Helper()
		h.wantPrompts(sent)
		wantHoldLines(t, h, staleHoldLine, func(delivery string) map[string]string {
			return map[string]string{
				"claim":            string(h.token),
				"delivery":         delivery,
				"pluginContract":   strconv.Itoa(registered),
				"daemonApiVersion": strconv.Itoa(refreshContract),
			}
		}, deliveries...)
	}

	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "outbox:42", Row: 42,
		Phase: phase.Implementing, Generation: 7, Entry: 3})
	for range 3 {
		h.observe(runtime.Alive)
	}
	first := h.pending().ID
	wantHeld(first)
	refuseAClaimWrite(t, h)
	for range 3 {
		h.observe(runtime.Alive)
	}
	wantHeld(first)

	if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, 7, 3); err != nil || !retired {
		t.Fatalf("the retirement of the held task = %t, %v; want it retired", retired, err)
	}
	h.must(RequestDeliver{Claim: h.token, Task: "carry the implementation on after the wait", ID: "outbox:43", Row: 43,
		Phase: phase.Implementing, Generation: 7, Entry: 4})
	for range 3 {
		h.observe(runtime.Alive)
	}
	second := h.pending().ID
	if second == first {
		t.Fatalf("the claim holds %s again, want the next task in its place", first)
	}
	wantHeld(first, second)
}

func TestATaskHeldBelowItsPluginFloorForARelaunchIsLoggedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		round        string
		relaunchable bool
	}{
		{name: "no update round is open", relaunchable: true},
		{name: "an update round is open on the claim", round: testRound, relaunchable: true},
		{name: "an update round is open where this daemon installs no plugin at the floor", round: testRound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := floorHarness(t)
			h.m.deps.PluginRelaunchable = tc.relaunchable
			if tc.round != "" {
				h.openUpdate(tc.round, testReasons)
			}
			wantHeld := func(deliveries ...string) {
				t.Helper()
				h.wantRound(tc.round)
				h.wantPrompts(0)
				h.wantCalls("Resume", 0)
				wantHoldLines(t, h, floorHoldLine, func(delivery string) map[string]string {
					return map[string]string{
						"claim":          string(h.token),
						"delivery":       delivery,
						"pluginContract": strconv.Itoa(olderContract),
						"required":       strconv.Itoa(floorContract),
					}
				}, deliveries...)
			}

			h.must(RequestDeliver{Claim: h.token, Task: markedTask, ID: "outbox:42", Row: 42, MinPluginContract: floorContract,
				Phase: phase.Implementing, Generation: 7, Entry: 3})
			for range 3 {
				h.observe(runtime.Alive)
			}
			first := h.pending().ID
			wantHeld(first)
			refuseAClaimWrite(t, h)
			for range 3 {
				h.observe(runtime.Alive)
			}
			wantHeld(first)

			if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, 7, 3); err != nil || !retired {
				t.Fatalf("the retirement of the held task = %t, %v; want it retired", retired, err)
			}
			h.must(RequestDeliver{Claim: h.token, Task: markedTask, ID: "outbox:43", Row: 43, MinPluginContract: floorContract,
				Phase: phase.Implementing, Generation: 7, Entry: 4})
			for range 3 {
				h.observe(runtime.Alive)
			}
			second := h.pending().ID
			if second == first {
				t.Fatalf("the claim holds %s again, want the next task in its place", first)
			}
			wantHeld(first, second)
		})
	}
}
