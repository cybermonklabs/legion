package sim

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// a1Main is A1's model at its final head, unedited, kept beside the summary model for this
// comparison alone.
const a1Main = "tests/models/agentsession/a1/agentsession.qnt"

// a1Fields are the fields both models must agree on in every state, in the order a failure names
// the first that differs.
var a1Fields = []string{
	"action", "picks", "log",
	"leaseEpoch", "leaseLive",
	"drvEpoch", "drvPhase", "drvSent", "drvKilled", "drvMissing",
	"inbox", "busyCall", "busyEpoch", "newest", "records",
	"pending", "toAck", "acked", "sends", "cancelSent",
	"crashes", "reconciledAt", "starts", "dupSeen",
}

// TestSummaryModelMatchesA1 runs A1's model and the summary model with the same seeds. Both have
// the same step tree and pick domains, so the simulator makes the same choices in both while their
// guards agree; the runs must then be equal, state by state. The last option set is
// TestSimulation/quint's, so the replay replays only runs this comparison covered.
func TestSummaryModelMatchesA1(t *testing.T) {
	q := modelreplay.Quint(t)
	compared := 0
	for _, set := range []struct {
		seed           string
		samples, steps int
	}{
		{"0x51a7", 2000, 40},
		{"0x1", 2000, 40},
		{"0x2", 2000, 40},
		{"0x3", 2000, 40},
		{"0x1234", 200, 60},
	} {
		name := fmt.Sprintf("seed=%s samples=%d steps=%d", set.seed, set.samples, set.steps)
		opts := modelreplay.RunOptions{Module: "agentsession", Seed: set.seed, Traces: set.samples, Samples: set.samples, Steps: set.steps}
		a1Opts, summaryOpts := opts, opts
		a1Opts.Main, summaryOpts.Main = a1Main, modelMain
		a1 := projectRuns(t, q, a1Opts, a1State)
		summary := projectRuns(t, q, summaryOpts, summaryState)
		if len(a1) != set.samples || len(summary) != set.samples {
			t.Fatalf("%s: A1's model gave %d runs and the summary model %d, want %d each", name, len(a1), len(summary), set.samples)
		}
		for run := range a1 {
			want, got := a1[run], summary[run]
			for i := range max(len(want.states), len(got.states)) {
				if i >= len(want.states) || i >= len(got.states) {
					t.Fatalf("%s: run %d (%s, %s): A1's run has %d states and the summary's %d", name, run, want.name, got.name, len(want.states), len(got.states))
				}
				for _, field := range a1Fields {
					if want.states[i][field] != got.states[i][field] {
						t.Fatalf("%s: run %d (%s, %s), state %d, action %s: %s differs\nA1:      %s\nsummary: %s",
							name, run, want.name, got.name, i, want.states[i]["action"], field, want.states[i][field], got.states[i][field])
					}
				}
			}
			compared++
		}
		t.Logf("%s: %d runs equal, state by state", name, len(a1))
	}
	t.Logf("%d runs compared", compared)
}

// projected is one run with each state reduced to the canonical text of the compared fields.
type projected struct {
	name   string
	states []map[string]string
}

// projectRuns runs a model and keeps the compared fields of each state, so one model's decoded traces
// are released before the other's are read.
func projectRuns(t *testing.T, q modelreplay.QuintRunner, opts modelreplay.RunOptions, fields func(modelreplay.Record) map[string]string) []projected {
	t.Helper()
	traces := q.Run(t, opts)
	out := make([]projected, len(traces))
	for i, tr := range traces {
		out[i].name = tr.Name
		for _, st := range tr.States {
			f := fields(st.Vars)
			f["action"] = st.Action
			f["picks"] = canon(st.NondetPicks)
			out[i].states = append(out[i].states, f)
		}
	}
	return out
}

func a1State(vars modelreplay.Record) map[string]string {
	lease := record(field(vars, "lease"))
	drivers := strMap(field(vars, "drivers"))
	ex := record(field(vars, "ex"))
	gw := record(field(vars, "gw"))
	ghost := record(field(vars, "ghost"))
	perDriver := func(key string) string {
		m := map[string]string{}
		for d, v := range drivers {
			m[d] = canon(record(v)[key])
		}
		return canon(m)
	}
	return map[string]string{
		"log":          canon(field(vars, "log")),
		"leaseEpoch":   canon(lease["epoch"]),
		"leaseLive":    canon(lease["live"]),
		"drvEpoch":     perDriver("epoch"),
		"drvPhase":     perDriver("phase"),
		"drvSent":      perDriver("sent"),
		"drvKilled":    perDriver("killed"),
		"drvMissing":   perDriver("missing"),
		"inbox":        canon(ex["inbox"]),
		"busyCall":     canon(ex["busyCall"]),
		"busyEpoch":    canon(ex["busyEpoch"]),
		"newest":       canon(ex["newest"]),
		"records":      canon(ex["records"]),
		"pending":      canon(gw["pending"]),
		"toAck":        canon(gw["toAck"]),
		"acked":        canon(gw["acked"]),
		"sends":        canon(gw["sends"]),
		"cancelSent":   canon(gw["cancelSent"]),
		"crashes":      canon(field(vars, "crashes")),
		"reconciledAt": canon(ghost["reconciledAt"]),
		"starts":       canon(ghost["starts"]),
		"dupSeen":      canon(ghost["dupSeen"]),
	}
}

func summaryState(vars modelreplay.Record) map[string]string {
	p := func(name string) modelreplay.Value { return field(vars, "agentsession::P::"+name) }
	perDriver := func(name string) string {
		m := map[string]string{}
		for d, v := range strMap(p(name)) {
			m[d] = canon(v)
		}
		return canon(m)
	}
	return map[string]string{
		"log":          canon(field(vars, "log")),
		"leaseEpoch":   canon(p("leaseEpoch")),
		"leaseLive":    canon(p("leaseLive")),
		"drvEpoch":     perDriver("drvEpoch"),
		"drvPhase":     perDriver("drvPhase"),
		"drvSent":      perDriver("drvSent"),
		"drvKilled":    perDriver("drvKilled"),
		"drvMissing":   perDriver("drvMissing"),
		"inbox":        canon(p("inbox")),
		"busyCall":     canon(p("busyCall")),
		"busyEpoch":    canon(p("busyEpoch")),
		"newest":       canon(p("newest")),
		"records":      canon(p("records")),
		"pending":      canon(p("pending")),
		"toAck":        canon(p("toAck")),
		"acked":        canon(p("acked")),
		"sends":        canon(p("sends")),
		"cancelSent":   canon(p("cancelSent")),
		"crashes":      canon(p("crashes")),
		"reconciledAt": canon(p("reconciledAt")),
		"starts":       canon(field(vars, "startList")),
		"dupSeen":      canon(len(set(p("dupSeen"))) > 0),
	}
}

func field(vars modelreplay.Record, name string) modelreplay.Value {
	v, ok := vars[name]
	if !ok {
		panic(fmt.Sprintf("the state has no variable %s", name))
	}
	return v
}

// canon is a value's text with sets, maps and records in a fixed order, so equal values give equal
// text whatever order the trace lists them in.
func canon(v any) string {
	switch x := v.(type) {
	case nil:
		return "nil"
	case bool:
		return fmt.Sprint(x)
	case string:
		return fmt.Sprintf("%q", x)
	case *big.Int:
		return x.String()
	case modelreplay.Tuple:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = canon(e)
		}
		return "tuple(" + strings.Join(parts, " ") + ")"
	case modelreplay.List:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = canon(e)
		}
		return "[" + strings.Join(parts, " ") + "]"
	case modelreplay.Set:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = canon(e)
		}
		slices.Sort(parts)
		return "{" + strings.Join(parts, " ") + "}"
	case modelreplay.Map:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = canon(e.Key) + "->" + canon(e.Value)
		}
		slices.Sort(parts)
		return "map(" + strings.Join(parts, " ") + ")"
	case modelreplay.Record:
		parts := make([]string, 0, len(x))
		for k, e := range x {
			parts = append(parts, k+":"+canon(e))
		}
		slices.Sort(parts)
		return "(" + strings.Join(parts, " ") + ")"
	case map[string]string:
		parts := make([]string, 0, len(x))
		for k, e := range x {
			parts = append(parts, fmt.Sprintf("%q->%s", k, e))
		}
		slices.Sort(parts)
		return "map(" + strings.Join(parts, " ") + ")"
	case modelreplay.Variant:
		return x.Tag + "(" + canon(x.Value) + ")"
	}
	panic(fmt.Sprintf("canon: unexpected %T %v", v, v))
}
