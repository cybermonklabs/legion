package sim

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// The model is module agentsession of tests/models/agentsession/agentsession.qnt, which imports
// protocol.qnt as P and keeps the session's log beside it; its README says what each of its parts
// stands for in the harness.
const (
	modelMain   = "tests/models/agentsession/agentsession.qnt"
	modelModule = "agentsession"
)

// protocolVar prefixes the variables of protocol.qnt in a trace of modelModule.
const protocolVar = modelModule + "::P::"

// modelCalls are the model's CALLS, in CALL_ORDER.
var modelCalls = []string{"c1", "c2"}

// entry is one entry of the model's log: kind, author and the fields of its kind.
type entry struct {
	Kind, Author, Delivery string
	Turn                   int64
	Call, Status           string
	Epoch, Covers          int64
	Placement              event.Placement
}

func (e entry) String() string {
	return fmt.Sprintf("{%s %s d=%q t=%d c=%q s=%q e=%d cov=%d placement=%q}", e.Kind, e.Author, e.Delivery, e.Turn, e.Call, e.Status, e.Epoch, e.Covers, e.Placement)
}

// command is a command in the model's executor inbox.
type command struct {
	Kind, Call string
	Calls      []string
	Epoch      int64
	Driver     string
}

// start is a tool process start: the call it ran and the epoch of the Run that started it.
type start struct {
	Call  string
	Epoch int64
}

type modelDriver struct {
	Epoch int64
}

// modelState is one state of the model, as the replay compares it.
type modelState struct {
	Log        []entry
	LeaseEpoch int64
	LeaseLive  bool
	Drivers    map[string]modelDriver
	Inbox      []command
	BusyCall   string
	Newest     int64
	Records    map[string]string
	Pending    []string
	Acked      []string
	Starts     []start
}

// readModel reads the model's variables of one ITF state.
func readModel(vars modelreplay.Record) (s modelState, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("read the model's state: %v", r)
		}
	}()
	for _, v := range list(need(vars, "log")) {
		r := record(v)
		s.Log = append(s.Log, entry{
			Kind: str(r["kind"]), Author: str(r["author"]), Delivery: str(r["delivery"]), Turn: num(r["turn"]),
			Call: str(r["call"]), Status: str(r["status"]), Epoch: num(r["epoch"]), Covers: num(r["covers"]),
		})
	}
	s.LeaseEpoch, s.LeaseLive = num(need(vars, protocolVar+"leaseEpoch")), boolean(need(vars, protocolVar+"leaseLive"))
	s.Drivers = map[string]modelDriver{}
	for k, v := range strMap(need(vars, protocolVar+"drvEpoch")) {
		s.Drivers[k] = modelDriver{Epoch: num(v)}
	}
	for _, v := range set(need(vars, protocolVar+"inbox")) {
		s.Inbox = append(s.Inbox, readCommand(v))
	}
	sortCommands(s.Inbox)
	s.BusyCall, s.Newest = str(need(vars, protocolVar+"busyCall")), num(need(vars, protocolVar+"newest"))
	s.Records = map[string]string{}
	for k, v := range strMap(need(vars, protocolVar+"records")) {
		s.Records[k] = str(v)
	}
	s.Pending, s.Acked = strSet(need(vars, protocolVar+"pending")), strSet(need(vars, protocolVar+"acked"))
	for _, v := range list(need(vars, "startList")) {
		r := record(v)
		s.Starts = append(s.Starts, start{Call: str(r["call"]), Epoch: num(r["epoch"])})
	}
	return s, nil
}

// need is the state's variable name; readModel turns its panic for a missing one into an error.
func need(vars modelreplay.Record, name string) modelreplay.Value {
	v, ok := vars[name]
	if !ok {
		panic(fmt.Sprintf("the state has no variable %s", name))
	}
	return v
}

// TestReadModelNamesMissingVariable: a state that lacks a variable the replay reads is an error that
// names it, and a state with each of them reads.
func TestReadModelNamesMissingVariable(t *testing.T) {
	zero := big.NewInt(0)
	full := func() modelreplay.Record {
		return modelreplay.Record{
			"log":                      modelreplay.List{},
			"startList":                modelreplay.List{},
			protocolVar + "leaseEpoch": zero,
			protocolVar + "leaseLive":  false,
			protocolVar + "drvEpoch":   modelreplay.Map{{Key: "d1", Value: zero}, {Key: "d2", Value: zero}},
			protocolVar + "inbox":      modelreplay.Set{},
			protocolVar + "busyCall":   "",
			protocolVar + "newest":     zero,
			protocolVar + "records":    modelreplay.Map{{Key: "c1", Value: "none"}, {Key: "c2", Value: "none"}},
			protocolVar + "pending":    modelreplay.Set{},
			protocolVar + "acked":      modelreplay.Set{},
		}
	}
	names := []string{protocolVar + "leaseEpoch"}
	for name := range full() {
		if name != names[0] {
			names = append(names, name)
		}
	}
	for _, name := range names {
		vars := full()
		delete(vars, name)
		if _, err := readModel(vars); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("a state without %s: got error %v, want one that names it", name, err)
		}
	}
	if _, err := readModel(full()); err != nil {
		t.Errorf("a state with every variable: %v", err)
	}
}

func readCommand(v modelreplay.Value) command {
	r := record(v)
	return command{Kind: str(r["kind"]), Call: str(r["call"]), Calls: strSet(r["calls"]), Epoch: num(r["epoch"]), Driver: str(r["driver"])}
}

func sortCommands(cs []command) {
	slices.SortFunc(cs, func(a, b command) int {
		return compareStrings(fmt.Sprint(a), fmt.Sprint(b))
	})
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// pick is the nondeterministic pick name of a state: its value, or false when the action did not
// pick it.
func pick(picks modelreplay.Record, name string) (modelreplay.Value, bool) {
	v, ok := picks[name].(modelreplay.Variant)
	if !ok || v.Tag != "Some" {
		return nil, false
	}
	return v.Value, true
}

func record(v modelreplay.Value) modelreplay.Record {
	r, ok := v.(modelreplay.Record)
	if !ok {
		panic(fmt.Sprintf("want a record, got %T %v", v, v))
	}
	return r
}

func list(v modelreplay.Value) modelreplay.List {
	l, ok := v.(modelreplay.List)
	if !ok {
		panic(fmt.Sprintf("want a list, got %T %v", v, v))
	}
	return l
}

func set(v modelreplay.Value) modelreplay.Set {
	s, ok := v.(modelreplay.Set)
	if !ok {
		panic(fmt.Sprintf("want a set, got %T %v", v, v))
	}
	return s
}

func str(v modelreplay.Value) string {
	s, ok := v.(string)
	if !ok {
		panic(fmt.Sprintf("want a string, got %T %v", v, v))
	}
	return s
}

func num(v modelreplay.Value) int64 {
	n, ok := v.(*big.Int)
	if !ok || !n.IsInt64() {
		panic(fmt.Sprintf("want an int64, got %T %v", v, v))
	}
	return n.Int64()
}

func boolean(v modelreplay.Value) bool {
	b, ok := v.(bool)
	if !ok {
		panic(fmt.Sprintf("want a bool, got %T %v", v, v))
	}
	return b
}

func strSet(v modelreplay.Value) []string {
	var out []string
	for _, x := range set(v) {
		out = append(out, str(x))
	}
	slices.Sort(out)
	return out
}

func strMap(v modelreplay.Value) map[string]modelreplay.Value {
	m, ok := v.(modelreplay.Map)
	if !ok {
		panic(fmt.Sprintf("want a map, got %T %v", v, v))
	}
	out := make(map[string]modelreplay.Value, len(m))
	for _, e := range m {
		out[str(e.Key)] = e.Value
	}
	return out
}
