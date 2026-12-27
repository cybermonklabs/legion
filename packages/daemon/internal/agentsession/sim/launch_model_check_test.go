package sim

import (
	"bytes"
	"embed"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// testdata/n7-launch holds MBT traces Quint sampled from the model at N7's pin
// c526a6c113ea649de84c9bfa6c510fd258343258, each cut at the first step of one launch or drain
// action (witness_<action>.itf.json). That pin's drain row is public; A3's names later made the
// challenge private, so these traces are evidence for the launch and drain state the parser
// reads, not for the rows a drain commits.
//
//go:embed testdata/n7-launch/*.itf.json
var n7Launch embed.FS

// launchWitness is the witness trace of action: its state before the action's step and after it,
// and the step's picks.
func launchWitness(t *testing.T, action string) (before, after modelreplay.State) {
	t.Helper()
	data, err := n7Launch.ReadFile("testdata/n7-launch/witness_" + action + ".itf.json")
	if err != nil {
		t.Fatal(err)
	}
	trace, err := modelreplay.ReadITF(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	n := len(trace.States)
	if n < 2 || trace.States[n-1].Action != action {
		t.Fatalf("the witness of %s ends with %q after %d states", action, trace.States[n-1].Action, n)
	}
	return trace.States[n-2], trace.States[n-1]
}

type launchView struct {
	PhysicalLive   []process
	ReservedLaunch []process
	ClaimedLaunch  []process
	ClosedLaunch   []process
	DupLaunch      []process
	DrainIssued    []drain
	BadLaunch      *bool
	BadDrain       *bool
}

func readLaunchView(t *testing.T, st modelreplay.State) launchView {
	t.Helper()
	s, err := readModel(st.Vars)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var v launchView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v.BadLaunch == nil || v.BadDrain == nil {
		t.Fatalf("the parsed state has no badLaunch or badDrain: %s", raw)
	}
	return v
}

// pickedProcess is the step's process pick t, decoded here rather than by readModel.
func pickedProcess(t *testing.T, st modelreplay.State) process {
	t.Helper()
	v, ok := pick(st.NondetPicks, "t")
	if !ok {
		t.Fatalf("%s picked no t", st.Action)
	}
	r := record(v)
	return process{Call: str(r["call"]), Inc: num(r["inc"]), Generation: num(r["generation"]), Instance: num(r["instance"])}
}

func rawNum(t *testing.T, st modelreplay.State, name string) int64 {
	t.Helper()
	v, ok := st.Vars[protocolVar+name]
	if !ok {
		t.Fatalf("the state has no %s", name)
	}
	return num(v)
}

// Each case checks the action's own effect, as protocol_executor.qnt and protocol_reaper.qnt write
// it, on the parsed state after the step, against the step's picks and raw variables.
func TestReadLaunchStateFromRealTraces(t *testing.T) {
	t.Run("reserveLaunch", func(t *testing.T) {
		before, after := launchWitness(t, "reserveLaunch")
		c, ok := pick(after.NondetPicks, "c")
		if !ok {
			t.Fatal("reserveLaunch picked no c")
		}
		was, now := readLaunchView(t, before), readLaunchView(t, after)
		inc := rawNum(t, after, "currentInc")
		if len(now.ReservedLaunch) != len(was.ReservedLaunch)+1 ||
			!slices.ContainsFunc(now.ReservedLaunch, func(p process) bool { return p.Call == str(c) && p.Inc == inc }) ||
			len(now.ClaimedLaunch) != len(was.ClaimedLaunch) {
			t.Fatalf("reserveLaunch(%q) under incarnation %d: reserved %v -> %v, claimed %v -> %v; want one more reservation of %q in %d, claims unchanged",
				str(c), inc, was.ReservedLaunch, now.ReservedLaunch, was.ClaimedLaunch, now.ClaimedLaunch, str(c), inc)
		}
	})
	t.Run("claimLaunch", func(t *testing.T) {
		before, after := launchWitness(t, "claimLaunch")
		p := pickedProcess(t, after)
		was, now := readLaunchView(t, before), readLaunchView(t, after)
		if slices.Contains(was.ClaimedLaunch, p) || !slices.Contains(now.ClaimedLaunch, p) || !slices.Contains(now.ReservedLaunch, p) {
			t.Fatalf("claimLaunch(%+v): claimed %v -> %v, reserved %v; want it newly claimed and still reserved", p, was.ClaimedLaunch, now.ClaimedLaunch, now.ReservedLaunch)
		}
	})
	t.Run("dupReserveLaunch", func(t *testing.T) {
		before, after := launchWitness(t, "dupReserveLaunch")
		p := pickedProcess(t, after)
		was, now := readLaunchView(t, before), readLaunchView(t, after)
		if slices.Contains(was.DupLaunch, p) || !slices.Contains(now.DupLaunch, p) || len(now.ClaimedLaunch) != len(was.ClaimedLaunch) {
			t.Fatalf("dupReserveLaunch(%+v): dup %v -> %v, claimed %v -> %v; want it newly a duplicate and no new claim", p, was.DupLaunch, now.DupLaunch, was.ClaimedLaunch, now.ClaimedLaunch)
		}
	})
	t.Run("abortLaunch", func(t *testing.T) {
		_, after := launchWitness(t, "abortLaunch")
		p := pickedProcess(t, after)
		now := readLaunchView(t, after)
		if !slices.Contains(now.ClosedLaunch, p) || slices.Contains(now.PhysicalLive, p) {
			t.Fatalf("abortLaunch(%+v): closed %v, physicalLive %v; want it closed and not live", p, now.ClosedLaunch, now.PhysicalLive)
		}
	})
	t.Run("handoffLaunch", func(t *testing.T) {
		_, after := launchWitness(t, "handoffLaunch")
		p := pickedProcess(t, after)
		now := readLaunchView(t, after)
		if p.Call != "" || !slices.Contains(now.ClosedLaunch, p) || !slices.Contains(now.PhysicalLive, p) {
			t.Fatalf("handoffLaunch(%+v): closed %v, physicalLive %v; want a reaper or helper ticket closed and its process live", p, now.ClosedLaunch, now.PhysicalLive)
		}
	})
	t.Run("confirmDrained", func(t *testing.T) {
		_, after := launchWitness(t, "confirmDrained")
		i, ok := pick(after.NondetPicks, "i")
		if !ok {
			t.Fatal("confirmDrained picked no i")
		}
		now := readLaunchView(t, after)
		request := rawNum(t, after, "stopCount")
		if !slices.ContainsFunc(now.DrainIssued, func(d drain) bool { return d.Inc == num(i) && d.Request == request }) || *now.BadDrain {
			t.Fatalf("confirmDrained(%d) at stop %d: drainIssued %v, badDrain %t; want a challenge for incarnation %d and request %d",
				num(i), request, now.DrainIssued, *now.BadDrain, num(i), request)
		}
	})
}

func TestReadModelNamesMissingLaunchVariable(t *testing.T) {
	for _, name := range []string{"physicalLive", "reservedLaunch", "claimedLaunch", "closedLaunch", "dupLaunch", "drainIssued", "badLaunch", "badDrain"} {
		t.Run(name, func(t *testing.T) {
			_, st := launchWitness(t, "confirmDrained")
			delete(st.Vars, protocolVar+name)
			if _, err := readModel(st.Vars); err == nil || !strings.Contains(err.Error(), protocolVar+name) {
				t.Fatalf("without %s: got %v; want an error naming it", name, err)
			}
		})
	}
}
