package sim

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

const (
	modelMain   = "tests/models/agentsession/agentsession.qnt"
	modelModule = "agentsession"
)

const protocolVar = modelModule + "::P::"

var modelCalls = []string{"c1", "c2"}

type entry struct {
	Kind, Author, Delivery string
	Turn                   int64
	Call, Status           string
	Epoch, Covers          int64
	// The stop request a row belongs to, and the executor identity an evidence row names.
	Request, Inc, Generation, Instance, Cutoff int64
	// What a stop_children roster or a stop_complete took; never nil, so a parser that drops it
	// is not read as an empty roster.
	Taken []string
}

func (e entry) String() string {
	return fmt.Sprintf("{%s %s d=%q t=%d c=%q s=%q e=%d cov=%d req=%d inc=%d gen=%d inst=%d cut=%d took=%v}",
		e.Kind, e.Author, e.Delivery, e.Turn, e.Call, e.Status, e.Epoch, e.Covers,
		e.Request, e.Inc, e.Generation, e.Instance, e.Cutoff, e.Taken)
}

type command struct {
	Kind, Call string
	Calls      []string
	Epoch      int64
	Driver     string
}

type start struct {
	Call  string
	Epoch int64
}

// process is a process the model counts as live or launched: its call ("" for a reaper or helper),
// incarnation, reaper generation and cgroup instance.
type process struct {
	Call                      string
	Inc, Generation, Instance int64
}

// drain is a drain challenge the log issued: the incarnation and instance it covers, the stop
// request it answers and the retirement cutoff.
type drain struct {
	Inc, Instance, Request, Cutoff int64
}

type modelDriver struct {
	Epoch int64
}

type modelState struct {
	Log                      []entry
	LeaseEpoch               int64
	LeaseLive                bool
	Drivers                  map[string]modelDriver
	Inbox                    []command
	BusyCall                 string
	Newest                   int64
	Records                  map[string]string
	Pending                  []string
	Acked                    []string
	Starts                   []start
	StopPending              bool
	StopCount, StopCut       int64
	ChildrenDone, Completing bool
	WaitingInputs            []string
	StopInputs               []string
	SettlingInputs           []string
	SettledInputs            []string
	ConsumedInputs           []string
	RetryNeeded              bool
	PhysicalLive             []process
	ReservedLaunch           []process
	ClaimedLaunch            []process
	ClosedLaunch             []process
	DupLaunch                []process
	DrainIssued              []drain
	BadLaunch, BadDrain      bool
	// Cancelled holds the calls whose planned turn the model cancelled (cancelled(turnOf(c))), so
	// a replayed refusal of a Run can be held to the model's reason. Traces from pins without
	// the variables leave it empty.
	Cancelled map[string]bool
}

func readModel(vars modelreplay.Record) (s modelState, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("read the model's state: %v", r)
		}
	}()
	for _, v := range list(need(vars, "log")) {
		r := record(v)
		s.Log = append(s.Log, entry{
			Kind: str(field(r, "kind")), Author: str(field(r, "author")), Delivery: str(field(r, "delivery")),
			Turn: num(field(r, "turn")), Call: str(field(r, "call")), Status: str(field(r, "status")),
			Epoch: num(field(r, "epoch")), Covers: num(field(r, "covers")),
			Request: num(field(r, "request")), Inc: num(field(r, "inc")),
			Generation: num(field(r, "generation")), Instance: num(field(r, "instance")),
			Cutoff: num(field(r, "cutoff")), Taken: strSet(field(r, "taken")),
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
	// The committed testdata traces come from model pins that held the variable stopPending; later
	// pins hold the set pendingStops and derive stopPending from it.
	if v, ok := vars[protocolVar+"pendingStops"]; ok {
		s.StopPending = len(set(v)) > 0
	} else {
		s.StopPending = boolean(need(vars, protocolVar+"stopPending"))
	}
	s.StopCount = num(need(vars, protocolVar+"stopCount"))
	s.StopCut = num(need(vars, protocolVar+"stopCut"))
	s.ChildrenDone = boolean(need(vars, protocolVar+"childrenDone"))
	s.Completing = boolean(need(vars, protocolVar+"completing"))
	s.WaitingInputs = strSet(need(vars, protocolVar+"waitingInputs"))
	s.StopInputs = strSet(need(vars, protocolVar+"stopInputs"))
	s.SettlingInputs = strSet(need(vars, protocolVar+"settlingInputs"))
	s.SettledInputs = strSet(need(vars, protocolVar+"settledInputs"))
	s.ConsumedInputs = strSet(need(vars, protocolVar+"consumedInputs"))
	s.RetryNeeded = boolean(need(vars, protocolVar+"retryNeeded"))
	s.PhysicalLive = processes(need(vars, protocolVar+"physicalLive"))
	s.ReservedLaunch = processes(need(vars, protocolVar+"reservedLaunch"))
	s.ClaimedLaunch = processes(need(vars, protocolVar+"claimedLaunch"))
	s.ClosedLaunch = processes(need(vars, protocolVar+"closedLaunch"))
	s.DupLaunch = processes(need(vars, protocolVar+"dupLaunch"))
	for _, v := range set(need(vars, protocolVar+"drainIssued")) {
		r := record(v)
		s.DrainIssued = append(s.DrainIssued, drain{Inc: num(r["inc"]), Instance: num(r["instance"]), Request: num(r["request"]), Cutoff: num(r["cutoff"])})
	}
	slices.SortFunc(s.DrainIssued, func(a, b drain) int { return compareStrings(fmt.Sprint(a), fmt.Sprint(b)) })
	s.BadLaunch = boolean(need(vars, protocolVar+"badLaunch"))
	s.BadDrain = boolean(need(vars, protocolVar+"badDrain"))
	for _, v := range list(need(vars, "startList")) {
		r := record(v)
		s.Starts = append(s.Starts, start{Call: str(r["call"]), Epoch: num(r["epoch"])})
	}
	s.Cancelled = map[string]bool{}
	if turns, ok := vars[protocolVar+"cancelledTurns"]; ok {
		cancelled := map[int64]bool{}
		for _, t := range set(turns) {
			cancelled[num(t)] = true
		}
		for c, t := range strMap(need(vars, protocolVar+"planTurn")) {
			if turn := num(t); turn > 0 && cancelled[turn] {
				s.Cancelled[c] = true
			}
		}
	}
	return s, nil
}

func need(vars modelreplay.Record, name string) modelreplay.Value {
	v, ok := vars[name]
	if !ok {
		panic(fmt.Sprintf("the state has no variable %s", name))
	}
	return v
}

// field is a field of a record the model always writes, such as a log entry's.
func field(r modelreplay.Record, name string) modelreplay.Value {
	v, ok := r[name]
	if !ok {
		panic(fmt.Sprintf("the record has no field %s", name))
	}
	return v
}

// processes reads a set of the model's process records, sorted.
func processes(v modelreplay.Value) []process {
	var out []process
	for _, x := range set(v) {
		r := record(x)
		out = append(out, process{Call: str(r["call"]), Inc: num(r["inc"]), Generation: num(r["generation"]), Instance: num(r["instance"])})
	}
	slices.SortFunc(out, func(a, b process) int { return compareStrings(fmt.Sprint(a), fmt.Sprint(b)) })
	return out
}

func TestReadModelNamesMissingVariable(t *testing.T) {
	zero := big.NewInt(0)
	full := func() modelreplay.Record {
		return modelreplay.Record{
			"log":                          modelreplay.List{},
			"startList":                    modelreplay.List{},
			protocolVar + "leaseEpoch":     zero,
			protocolVar + "leaseLive":      false,
			protocolVar + "drvEpoch":       modelreplay.Map{{Key: "d1", Value: zero}, {Key: "d2", Value: zero}},
			protocolVar + "inbox":          modelreplay.Set{},
			protocolVar + "busyCall":       "",
			protocolVar + "newest":         zero,
			protocolVar + "records":        modelreplay.Map{{Key: "c1", Value: "none"}, {Key: "c2", Value: "none"}},
			protocolVar + "pending":        modelreplay.Set{},
			protocolVar + "acked":          modelreplay.Set{},
			protocolVar + "stopPending":    false,
			protocolVar + "stopCount":      zero,
			protocolVar + "stopCut":        zero,
			protocolVar + "childrenDone":   false,
			protocolVar + "completing":     false,
			protocolVar + "waitingInputs":  modelreplay.Set{},
			protocolVar + "stopInputs":     modelreplay.Set{},
			protocolVar + "settlingInputs": modelreplay.Set{},
			protocolVar + "settledInputs":  modelreplay.Set{},
			protocolVar + "consumedInputs": modelreplay.Set{},
			protocolVar + "retryNeeded":    false,
			protocolVar + "physicalLive":   modelreplay.Set{},
			protocolVar + "reservedLaunch": modelreplay.Set{},
			protocolVar + "claimedLaunch":  modelreplay.Set{},
			protocolVar + "closedLaunch":   modelreplay.Set{},
			protocolVar + "dupLaunch":      modelreplay.Set{},
			protocolVar + "drainIssued":    modelreplay.Set{},
			protocolVar + "badLaunch":      false,
			protocolVar + "badDrain":       false,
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
