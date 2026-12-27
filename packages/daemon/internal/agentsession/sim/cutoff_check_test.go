package sim

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// The checker the Stop schedules apply to their real logs (reaperCutoffs), held to Main's v120
// rule on hand-written logs, so a schedule's green cutoff result comes from an instrument shown to
// fail. Each case is a log the rule must accept or refuse; none stands for an outcome of the system.
func TestTheReaperCutoffCheckFollowsTheGenerationsOwnLastStart(t *testing.T) {
	inc := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	other := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	row := func(seq int64, kind event.Kind, body any) event.Event {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return event.Event{Seq: seq, Kind: kind, Body: raw}
	}
	start := func(seq int64, call string, in uuid.UUID, gen int64) event.Event {
		return row(seq, event.KindToolStarted, event.ToolStarted{CallID: call, ExecutorIncarnation: in.String(), Generation: gen})
	}
	report := func(seq int64, in uuid.UUID, gen, cutoff int64, scope string) event.Event {
		return row(seq, event.KindProcessesEnded, event.ProcessesEnded{
			Incarnation: event.Incarnation{Incarnation: in}, Generation: gen, Cutoff: cutoff, Scope: scope})
	}
	filler := func(seq int64) event.Event { return row(seq, event.KindInput, map[string]string{"text": "x"}) }
	// Generation 1 starts c1 at seq 17, after sixteen unrelated rows.
	var gen1 []event.Event
	for s := int64(1); s <= 16; s++ {
		gen1 = append(gen1, filler(s))
	}
	gen1 = append(gen1, start(17, "c1", inc, 1))

	for _, tc := range []struct {
		name string
		log  []event.Event
		want string // "" for no violation, else a fragment of the one violation
	}{
		{"the start's real sequence after interleaved rows", append(append([]event.Event{}, gen1...), report(18, inc, 1, 17, "")), ""},
		{"a count of starts, not their sequence", append(append([]event.Event{}, gen1...), report(18, inc, 1, 1, "")), "has cutoff 1"},
		{"an inflated cutoff", append(append([]event.Event{}, gen1...), report(18, inc, 1, 18, "")), "has cutoff 18"},
		{"a generation that started nothing after one that did (Main's counterexample)",
			append(append([]event.Event{}, gen1...), report(18, inc, 1, 17, ""), filler(19), report(20, inc, 2, 0, "")), ""},
		{"the incarnation-wide watermark for a generation that started nothing",
			append(append([]event.Event{}, gen1...), report(18, inc, 1, 17, ""), report(20, inc, 2, 17, "")), "has cutoff 17"},
		{"a retry in generation 2 leaves generation 1's start where it was",
			append(append([]event.Event{}, gen1...), start(25, "c2", inc, 2), report(26, inc, 1, 17, ""), report(27, inc, 2, 25, "")), ""},
		{"a stale cutoff that a retry would have rewritten",
			append(append([]event.Event{}, gen1...), start(25, "c2", inc, 2), report(26, inc, 1, 25, "")), "has cutoff 25"},
		{"another incarnation's start does not count", append(append([]event.Event{}, gen1...), report(18, other, 1, 0, "")), ""},
		{"a group report is not a reaper report", append(append([]event.Event{}, gen1...), report(18, inc, 1, 99, "session_cgroup")), ""},
		{"a second start of a committed call", append(append([]event.Event{}, gen1...), start(20, "c1", inc, 2)), "second tool_started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, bad := reaperCutoffs(tc.log)
			switch {
			case tc.want == "" && len(bad) != 0:
				t.Fatalf("refused a log the rule accepts: %v", bad)
			case tc.want != "" && (len(bad) != 1 || !strings.Contains(bad[0], tc.want)):
				t.Fatalf("got %v, want exactly one violation containing %q", bad, tc.want)
			}
		})
	}
}
