package sim

import (
	"bytes"
	"embed"
	"encoding/json"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// testdata/n7-rows holds MBT traces Quint sampled from the model at N7's durable-row pin
// c526a6c113ea649de84c9bfa6c510fd258343258, each cut at the first step of one action; for an
// action that commits rows, the first step that did. That pin predates the aggregate
// evidence_settled row and the private drain, so these traces are evidence for the parser's
// reading of the rows they hold, and for nothing about how evidence clears a wait.
//
//go:embed testdata/n7-rows/*.itf.json
var n7Rows embed.FS

func rowWitness(t *testing.T, action string) (before, after modelreplay.State) {
	t.Helper()
	data, err := n7Rows.ReadFile("testdata/n7-rows/witness_" + action + ".itf.json")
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

// row is a log entry as this test reads it back from readModel's state. readModel refuses an
// entry that lacks a field, so a value here is the model's own.
type row struct {
	Kind, Author, Call, Status                 string
	Epoch                                      int64
	Request, Inc, Generation, Instance, Cutoff int64
	Taken                                      []string
}

func rows(t *testing.T, st modelreplay.State) []row {
	t.Helper()
	s, err := readModel(st.Vars)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(s.Log)
	if err != nil {
		t.Fatal(err)
	}
	var out []row
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// appended is what the step's transaction committed: the rows after the step beyond those before.
func appended(t *testing.T, before, after modelreplay.State) []row {
	t.Helper()
	was, now := rows(t, before), rows(t, after)
	if len(now) < len(was) || (len(was) > 0 && !reflect.DeepEqual(now[:len(was)], was)) {
		t.Fatalf("%s rewrote the log: %d rows before, %d after", after.Action, len(was), len(now))
	}
	return now[len(was):]
}

func intPick(t *testing.T, st modelreplay.State, name string) int64 {
	t.Helper()
	v, ok := pick(st.NondetPicks, name)
	if !ok {
		t.Fatalf("%s picked no %s", st.Action, name)
	}
	return num(v)
}

// rawAt is the value of an int -> int variable at key, read from the ITF state directly.
func rawAt(t *testing.T, st modelreplay.State, name string, key int64) int64 {
	t.Helper()
	v, ok := st.Vars[protocolVar+name]
	if !ok {
		t.Fatalf("the state has no %s", name)
	}
	m, ok := v.(modelreplay.Map)
	if !ok {
		t.Fatalf("%s is %T, not a map", name, v)
	}
	for _, e := range m {
		if k, ok := e.Key.(*big.Int); ok && k.Int64() == key {
			return num(e.Value)
		}
	}
	t.Fatalf("%s has no key %d", name, key)
	return 0
}

// supersededDrainRow is the public row the pinned model still commits for a drain challenge.
// A3's names made the challenge private, so the corrected pin commits none.
const supersededDrainRow = "drain_confirmed"

// publicRows are the row kinds the agreed mapping lets a transaction commit, with the superseded
// drain row while the pin still writes it. A witness that commits anything else is a change
// nobody told N8 about.
var publicRows = []string{
	"input", "turn_started", "model_reply", "tool_planned", "tool_started", "tool_result",
	"turn_ended", "cancel_requested", "cancel_applied", "checkpoint", "model_charge",
	"stop_requested", "stop_children", "stop_complete", "launch_reserved",
	"cgroup_retired", "processes_lost", "processes_ended", "calls_fenced", supersededDrainRow,
}

// Every row any witness commits is one the agreed mapping names.
func TestWitnessesCommitOnlyKnownRows(t *testing.T) {
	names, err := n7Rows.ReadDir("testdata/n7-rows")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("no row witness is embedded")
	}
	for _, f := range names {
		action := strings.TrimSuffix(strings.TrimPrefix(f.Name(), "witness_"), ".itf.json")
		t.Run(action, func(t *testing.T) {
			_, after := rowWitness(t, action)
			for _, r := range rows(t, after) {
				if !slices.Contains(publicRows, r.Kind) {
					t.Errorf("the witness of %s holds the row %s, which the agreed mapping does not name", action, r.Kind)
				}
			}
		})
	}
}

// Each case is one line of N7's action-to-row mapping (ImplA1, c526a6c): the kinds and their order
// one step's transaction commits, and the fields the step's picks and the state after it fix.
func TestStepCommitsItsRows(t *testing.T) {
	t.Run("stopRequest", func(t *testing.T) {
		before, after := rowWitness(t, "stopRequest")
		n := rawNum(t, after, "stopCount")
		got := appended(t, before, after)
		if len(got) != 2 || got[0].Kind != "stop_requested" || got[1].Kind != "stop_children" ||
			got[0].Author != "gateway" || got[1].Author != "gateway" || got[0].Request != n || got[1].Request != n ||
			len(got[1].Taken) != 0 {
			t.Fatalf("stopRequest committed %+v; want stop_requested then stop_children, both by the gateway for request %d, the roster empty", got, n)
		}
	})
	t.Run("reserveLaunch", func(t *testing.T) {
		before, after := rowWitness(t, "reserveLaunch")
		c, _ := pick(after.NondetPicks, "c")
		inc := rawNum(t, after, "currentInc")
		got := appended(t, before, after)
		if len(got) != 1 || got[0].Kind != "launch_reserved" || got[0].Author != "executor" || got[0].Call != str(c) ||
			got[0].Inc != inc || got[0].Instance != rawAt(t, after, "instance", inc) {
			t.Fatalf("reserveLaunch(%q) committed %+v; want one launch_reserved by the executor for %q in incarnation %d and its instance", str(c), got, str(c), inc)
		}
	})
	t.Run("exRun", func(t *testing.T) {
		before, after := rowWitness(t, "exRun")
		v, ok := pick(after.NondetPicks, "cmd")
		if !ok {
			t.Fatal("exRun picked no cmd")
		}
		cmd := readCommand(v)
		inc := rawNum(t, after, "currentInc")
		got := appended(t, before, after)
		if len(got) != 2 || got[0].Kind != "launch_reserved" || got[1].Kind != "tool_started" ||
			got[0].Call != cmd.Call || got[1].Call != cmd.Call || got[1].Epoch != cmd.Epoch || got[0].Inc != inc {
			t.Fatalf("exRun(%+v) committed %+v; want launch_reserved then tool_started for %s in incarnation %d", cmd, got, cmd.Call, inc)
		}
	})
	t.Run("exRunCrash", func(t *testing.T) {
		before, after := rowWitness(t, "exRunCrash")
		got := appended(t, before, after)
		if len(got) != 1 || got[0].Kind != "launch_reserved" {
			t.Fatalf("exRunCrash committed %+v; want the reservation alone, with no tool_started", got)
		}
	})
	t.Run("cgroupRetired", func(t *testing.T) {
		before, after := rowWitness(t, "cgroupRetired")
		i := intPick(t, after, "i")
		got := appended(t, before, after)
		if len(got) != 1 || got[0].Kind != "cgroup_retired" || got[0].Inc != i || got[0].Request != rawNum(t, after, "stopCount") ||
			got[0].Instance != rawAt(t, after, "instance", i) {
			t.Fatalf("cgroupRetired(%d) committed %+v; want one cgroup_retired for incarnation %d, the pending request and its instance", i, got, i)
		}
	})
	// The drain challenge is private (ImplA3 and ImplA1, 2026-12-27): it lives in a stop_drains
	// row the session log does not publish, and its only public trace is a processes_ended's
	// drain id. The pinned model still commits drain_confirmed, so this case holds that one
	// superseded row and nothing else, and fails the moment the corrected pin drops it.
	t.Run("confirmDrained", func(t *testing.T) {
		before, after := rowWitness(t, "confirmDrained")
		i := intPick(t, after, "i")
		got := appended(t, before, after)
		if len(got) != 1 || got[0].Kind != supersededDrainRow {
			t.Fatalf("confirmDrained(%d) committed %+v; want no public row once the challenge is private, and at this pin only the superseded %s", i, got, supersededDrainRow)
		}
	})
	t.Run("processesLost", func(t *testing.T) {
		before, after := rowWitness(t, "processesLost")
		i := intPick(t, after, "i")
		got := appended(t, before, after)
		if len(got) != 1 || got[0].Kind != "processes_lost" || got[0].Inc != i || got[0].Request != rawNum(t, after, "stopCount") ||
			got[0].Generation != rawAt(t, after, "gen", i) {
			t.Fatalf("processesLost(%d) committed %+v; want one processes_lost for incarnation %d, its generation and the pending request", i, got, i)
		}
	})
	t.Run("fenceExecutor", func(t *testing.T) {
		before, after := rowWitness(t, "fenceExecutor")
		i := intPick(t, after, "i")
		got := appended(t, before, after)
		if len(got) == 0 || got[0].Kind != "calls_fenced" || got[0].Author != "driver" || got[0].Inc != i {
			t.Fatalf("fenceExecutor(_, %d) committed %+v; want calls_fenced by the driver for incarnation %d first", i, got, i)
		}
		for _, r := range got[1:] {
			if r.Kind != "tool_result" || r.Status != "may_have_run" {
				t.Fatalf("fenceExecutor committed %+v after calls_fenced; want only may_have_run results", r)
			}
		}
	})
	t.Run("completeStop", func(t *testing.T) {
		before, after := rowWitness(t, "completeStop")
		got := appended(t, before, after)
		if len(got) != 1 || got[0].Kind != "stop_complete" || got[0].Author != "driver" || got[0].Request != rawNum(t, after, "stopCount") {
			t.Fatalf("completeStop committed %+v; want one stop_complete by the driver for the request, naming what it took", got)
		}
	})
	for _, physical := range []string{"cgroupKill", "cgroupObserveEmpty", "cgroupEnded", "endProcesses", "reaperDies"} {
		t.Run(physical, func(t *testing.T) {
			before, after := rowWitness(t, physical)
			if got := appended(t, before, after); len(got) != 0 {
				t.Fatalf("%s, a physical step, committed %+v; want no row", physical, got)
			}
		})
	}
}

func TestReadModelNamesMissingEntryField(t *testing.T) {
	for _, field := range []string{"request", "inc", "generation", "instance", "cutoff", "taken"} {
		t.Run(field, func(t *testing.T) {
			_, st := rowWitness(t, "stopRequest")
			entries := list(st.Vars["log"])
			last := record(entries[len(entries)-1])
			delete(last, field)
			if _, err := readModel(st.Vars); err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("a log entry without %s: got %v; want an error naming it", field, err)
			}
		})
	}
}
