package supervise

import (
	"log/slog"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const (
	staleHoldLine = "supervise: the process speaks another plugin contract, so this daemon refuses its every legion call; the task waits for the process the refresh lane's relaunch starts"
	floorHoldLine = "supervise: a plugin floor holds the pending task back from this session's older plugin; it goes with the relaunch that brings a plugin at the floor"
	floorWarnLine = "supervise: the pending task needs a newer plugin than this session registered, and no relaunch of this daemon can bring one, so the task stays owed and is not sent"
)

func wantHoldLines(t *testing.T, h *harness, line string, level slog.Level, attrs func(delivery string) map[string]string, deliveries ...string) {
	t.Helper()
	records := h.records.of(line)
	if len(records) != len(deliveries) {
		t.Fatalf("%q was written %d times, want once for each of the held deliveries %v", line, len(records), deliveries)
	}
	for i, r := range records {
		if r.level != level {
			t.Fatalf("%q is %s, want %s", line, r.level, level)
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
		wantHoldLines(t, h, staleHoldLine, slog.LevelInfo, func(delivery string) map[string]string {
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

func TestATaskHeldBelowItsPluginFloorIsLoggedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		round        string
		relaunchable bool
		line         string
		level        slog.Level
	}{
		{name: "no update round is open", relaunchable: true, line: floorHoldLine, level: slog.LevelInfo},
		{name: "an update round is open on the claim", round: testRound, relaunchable: true, line: floorHoldLine, level: slog.LevelInfo},
		{name: "an update round is open where this daemon installs no plugin at the floor", round: testRound, line: floorWarnLine, level: slog.LevelWarn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := floorHarness(t)
			h.m.deps.PluginRelaunchable = tc.relaunchable
			if tc.round != "" {
				h.openUpdate(tc.round, testReasons)
			}
			why := h.m.floorHoldReason(floorContract)
			wantHeld := func(deliveries ...string) {
				t.Helper()
				h.wantRound(tc.round)
				h.wantPrompts(0)
				h.wantCalls("Resume", 0)
				wantHoldLines(t, h, tc.line, tc.level, func(delivery string) map[string]string {
					attrs := map[string]string{
						"claim":          string(h.token),
						"delivery":       delivery,
						"pluginContract": strconv.Itoa(olderContract),
						"required":       strconv.Itoa(floorContract),
					}
					if tc.line == floorWarnLine {
						attrs["why"] = why
					}
					return attrs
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
