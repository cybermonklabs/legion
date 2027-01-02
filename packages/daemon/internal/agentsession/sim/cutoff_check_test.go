//go:build linux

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
func TestTheCutoffCheckFollowsEachScopesRule(t *testing.T) {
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
	// D32: a retirement of instance 7 for stop request 3 persists head h, and a group report for
	// that instance and request must echo it.
	retire := func(seq int64, in uuid.UUID, h int64) event.Event {
		return row(seq, event.KindCgroupRetired, event.CgroupRetired{
			Incarnation: event.Incarnation{Incarnation: in}, CgroupID: 7, RequestSeq: 3, Cutoff: h})
	}
	group := func(seq int64, in uuid.UUID, cutoff int64) event.Event {
		return row(seq, event.KindProcessesEnded, event.ProcessesEnded{
			Incarnation: event.Incarnation{Incarnation: in}, Generation: 1, Cutoff: cutoff, Scope: "session_cgroup",
			CgroupID: 7, RequestSeq: 3})
	}
	noTool := func(rows ...event.Event) []event.Event {
		var out []event.Event
		for s := int64(1); s <= 5; s++ {
			out = append(out, filler(s))
		}
		return append(out, rows...)
	}
	// Generation 1 starts c1 at seq 17, after sixteen unrelated rows.
	var gen1 []event.Event
	for s := int64(1); s <= 16; s++ {
		gen1 = append(gen1, filler(s))
	}
	gen1 = append(gen1, start(17, "c1", inc, 1))
	logOf := func(rows ...event.Event) []event.Event { return append(append([]event.Event{}, gen1...), rows...) }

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
		// D32, the group scope.
		{"a group report echoes its retirement's head after unrelated rows",
			logOf(filler(18), filler(19), filler(20), retire(21, inc, 20), group(22, inc, 20)), ""},
		{"a group report carrying the generation's start, not the head",
			logOf(filler(18), filler(19), filler(20), retire(21, inc, 20), group(22, inc, 17)), "its retirement recorded head 20"},
		{"a group report carrying a head read later, at the challenge",
			logOf(retire(18, inc, 17), filler(19), filler(20), filler(21), group(22, inc, 21)), "its retirement recorded head 17"},
		{"a retirement without a tool persists the head, not 0", noTool(retire(6, inc, 5), group(7, inc, 5)), ""},
		{"a group report of 0 for a retirement without a tool", noTool(retire(6, inc, 5), group(7, inc, 0)), "has cutoff 0"},
		{"a retirement recording its own sequence", logOf(retire(18, inc, 18)), "not a head captured before it"},
		{"a retirement head below a start", logOf(retire(18, inc, 16)), "below generation"},
		{"a group report that answers no retirement", logOf(group(18, inc, 17)), "answers no retirement"},
		{"a reaper report carrying the group head (cross-scope)",
			logOf(filler(18), filler(19), filler(20), retire(21, inc, 20), report(22, inc, 1, 20, "delegated")), "has cutoff 20"},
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
